//go:build unix

package gate

import (
	"bytes"
	"encoding/binary"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/test/harness"
)

const bigSize = 10_000_000_000

// generated is a file that is never written here. Every block differs, so that
// no block can be answered by another from the cache.
type generated struct{ size int64 }

func (f generated) ReadAt(p []byte, off int64) (int, error) {
	n := 0
	for n < len(p) && off < f.size {
		block := off / api.BlockSize
		var seed [32]byte
		binary.LittleEndian.PutUint64(seed[:], uint64(block)+1)
		data := make([]byte, api.BlockSize)
		rand.NewChaCha8(seed).Read(data)
		copied := copy(p[n:], data[off%api.BlockSize:min(int64(api.BlockSize), f.size-block*api.BlockSize)])
		n, off = n+copied, off+int64(copied)
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// settled waits until nothing has come from the server for two seconds, so that
// read-ahead is counted too, and returns the total.
func settled(g *gate, p *harness.Proxy) int64 {
	last, since := p.Bytes(harness.FromServer), time.Now()
	for time.Since(since) < 2*time.Second && g.ctx.Err() == nil {
		time.Sleep(100 * time.Millisecond)
		if now := p.Bytes(harness.FromServer); now != last {
			last, since = now, time.Now()
		}
	}
	return last
}

func TestStreams(t *testing.T) {
	g := start(t)
	var disk unix.Statfs_t
	g.must(unix.Statfs(os.TempDir(), &disk))
	if free := int64(disk.Bavail) * int64(disk.Bsize); free < 2*bigSize {
		g.open("not run: the disk has %d GB free and the file needs 20", free/1e9)
		return
	}
	server := g.drive("films")
	drive, err := client.New(client.Config{URL: server.URL, Token: server.Token}).Open(g.ctx, "films")
	g.must(err)
	source := generated{bigSize}
	began := time.Now()
	content, err := client.Upload(g.ctx, drive, source, bigSize)
	g.must(err)
	_, err = drive.Commit(g.ctx, api.CommitRequest{Key: "big", Ops: []api.Op{{Kind: api.OpPut, Path: "film.bin", Content: content}}})
	g.must(err)
	g.Logf("10 GB stored in %s", time.Since(began))

	proxy := g.proxy(server)
	mnt := g.mount(g.signedIn(proxy.URL, server.Token, "films"), "films")
	name := filepath.Join(mnt, "film.bin")
	info, err := os.Stat(name)
	g.must(err)
	if info.Size() != bigSize {
		g.broken("the mounted file has %d bytes", info.Size())
		return
	}

	// read opens the file, reads length bytes at off, and says how long the
	// first 64 KiB took and what crossed the network for all of it.
	read := func(off, length int64) (time.Duration, int64) {
		before := settled(g, proxy)
		got, want := make([]byte, length), make([]byte, length)
		began := time.Now()
		f, err := os.Open(name)
		g.must(err)
		defer f.Close()
		_, err = f.ReadAt(got[:64<<10], off)
		first := time.Since(began)
		g.must(err)
		_, err = f.ReadAt(got[64<<10:], off+64<<10)
		g.must(err)
		source.ReadAt(want, off)
		if !bytes.Equal(got, want) {
			g.broken("a read at %d returned other bytes", off)
		}
		return first, settled(g, proxy) - before
	}

	const mib = 1 << 20
	spots := []struct {
		name string
		off  int64
	}{
		{"inside a block", bigSize / 2},
		// Two blocks have to come for this one.
		{"across two blocks", 1300*api.BlockSize - mib/2},
	}
	for _, spot := range spots {
		first, fetched := read(spot.off, mib)
		g.note("1 MiB %s of the middle: %.2f MiB fetched, first 64 KiB after %s ms", spot.name, float64(fetched)/mib, ms(first))
		if fetched < mib {
			g.broken("only %d bytes crossed the network, so the read was not cold", fetched)
		}
		if fetched > 12*mib {
			g.broken("%s: fetched %.2f MiB, over 12", spot.name, float64(fetched)/mib)
		}
	}

	// A player: open once, jump, read a little, jump again.
	f, err := os.Open(name)
	g.must(err)
	defer f.Close()
	const seeks, piece = 20, 256 << 10
	pick := rand.New(rand.NewPCG(1, 2))
	before := settled(g, proxy)
	var waits []time.Duration
	got, want := make([]byte, piece), make([]byte, piece)
	for range seeks {
		off := pick.Int64N(bigSize - piece)
		began := time.Now()
		_, err := f.ReadAt(got, off)
		waits = append(waits, time.Since(began))
		g.must(err)
		source.ReadAt(want, off)
		if !bytes.Equal(got, want) {
			g.broken("a seek to %d returned other bytes", off)
		}
	}
	fetched := settled(g, proxy) - before
	slices.Sort(waits)
	g.note("20 seeks of 256 KiB: p50 %s ms, max %s ms, %.0f MiB fetched for 5 MiB read", ms(percentile(waits, 50)), ms(waits[len(waits)-1]), float64(fetched)/mib)
	g.note("file of %d bytes, loopback, bytes counted at a TCP proxy", info.Size())
}
