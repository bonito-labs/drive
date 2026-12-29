//go:build unix

package gate

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/test/harness"
)

// written is one version a server said it had.
type written struct {
	path string
	rev  int64
	sum  [32]byte
	at   time.Time
}

// put writes a new version on top of rev, or a new file if rev is 0.
func (g *gate) put(d api.Drive, path string, rev int64, data []byte) (written, error) {
	content, err := client.Upload(g.ctx, d, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return written{}, err
	}
	result, err := d.Commit(g.ctx, api.CommitRequest{Key: fmt.Sprintf("%x", random(16)),
		Ops: []api.Op{{Kind: api.OpPut, Path: path, Base: rev, Content: content}}})
	if err != nil {
		return written{}, err
	}
	entry, err := d.Stat(g.ctx, path)
	if err != nil {
		return written{}, err
	}
	if len(result.Results) != 1 {
		return written{}, fmt.Errorf("put %s: %d results", path, len(result.Results))
	}
	return written{path, entry.Rev, sha256.Sum256(data), time.Now()}, nil
}

func (g *gate) drivenAt(url, token string) api.Drive {
	g.Helper()
	d, err := client.New(client.Config{URL: url, Token: token}).Open(g.ctx, "saved")
	g.must(err)
	return d
}

// versions is every version of a file, by the rev that made it.
func (g *gate) versions(d api.Drive, path string) map[int64][32]byte {
	g.Helper()
	entry, err := d.Stat(g.ctx, path)
	g.must(err)
	found := map[int64][32]byte{}
	var before int64
	for {
		page, err := d.History(g.ctx, api.HistoryOptions{Path: path, Before: before, Limit: 200})
		g.must(err)
		if len(page.Changes) == 0 {
			return found
		}
		for _, c := range page.Changes {
			before = c.Seq
			r, err := api.OpenFile(g.ctx, d, entry.ID, c.Entry.Rev)
			g.must(err)
			data, err := io.ReadAll(r)
			g.must(err)
			found[c.Entry.Rev] = sha256.Sum256(data)
		}
		if before <= 1 {
			return found
		}
	}
}

func TestRecover(t *testing.T) {
	g := start(t)
	server := g.drive("saved")
	drive := g.drivenAt(server.URL, server.Token)

	// Enough to copy that the writers get commits in while the backup runs.
	for i := range 40 {
		_, err := g.put(drive, fmt.Sprintf("bulk/%02d.bin", i), 0, random(5<<20))
		g.must(err)
	}

	laptop := g.signedIn(server.URL, server.Token, "saved")
	mnt := g.mount(laptop, "saved")
	save := func(name, content string) { g.must(os.WriteFile(filepath.Join(mnt, name), []byte(content), 0o644)) }
	onServer := func(d api.Drive, path, content string) error {
		return eventually(g.ctx, 90*time.Second, func() error {
			e, err := d.Stat(g.ctx, path)
			if err != nil {
				return err
			}
			r, err := api.OpenFile(g.ctx, d, e.ID, 0)
			if err != nil {
				return err
			}
			data, err := io.ReadAll(r)
			if err == nil && string(data) != content {
				err = fmt.Errorf("%s holds %.100q", path, data)
			}
			return err
		})
	}
	save("before.txt", "from the mount before the backup\n")
	g.must(onServer(drive, "before.txt", "from the mount before the backup\n"))

	var mu sync.Mutex
	var acked []written
	var wg sync.WaitGroup
	done := make(chan struct{})
	for w := range 3 {
		wg.Go(func() {
			revs := map[string]int64{}
			for i := 0; ; i++ {
				select {
				case <-done:
					return
				default:
				}
				path, size := fmt.Sprintf("w%d/f%d.bin", w, i%5), 1<<10
				if i%7 == 0 {
					size = 5 << 20
				}
				v, err := g.put(drive, path, revs[path], random(size))
				if err != nil {
					g.Errorf("writing while backing up: %v", err)
					return
				}
				revs[path] = v.rev
				mu.Lock()
				acked = append(acked, v)
				mu.Unlock()
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
	time.Sleep(2 * time.Second)
	backup := filepath.Join(g.TempDir(), "backup")
	admin := g.home()
	began := time.Now()
	g.run(admin, "admin", "backup", backup, "--data", server.Data)
	ended := time.Now()
	time.Sleep(2 * time.Second)
	close(done)
	wg.Wait()
	if g.Failed() {
		return
	}
	var before, during, after int
	for _, v := range acked {
		switch {
		case v.at.Before(began):
			before++
		case v.at.Before(ended):
			during++
		default:
			after++
		}
	}
	if during == 0 {
		g.broken("no write was answered during the %s of the backup, so it was not of a busy server", ended.Sub(began))
	}

	save("after.txt", "from the mount after the backup\n")
	g.must(onServer(drive, "after.txt", "from the mount after the backup\n"))
	info, err := drive.Info(g.ctx)
	g.must(err)
	g.must(server.Stop())
	save("offline.txt", "saved while the server was down\n")

	elsewhere := g.home()
	data := filepath.Join(elsewhere.Dir, "data")
	g.run(elsewhere, "admin", "restore", backup, "--data", data)
	g.run(elsewhere, "admin", "verify", "--data", data)
	address, err := url.Parse(server.URL)
	g.must(err)
	restored := g.server(harness.Options{Home: elsewhere.Dir, Data: data, Addr: address.Host})
	g.run(elsewhere, "admin", "sign-in", "--data", data)
	g.run(elsewhere, "ls", "--drive", "saved")
	drive = g.drivenAt(restored.URL, server.Token)
	now, err := drive.Info(g.ctx)
	g.must(err)
	if now.Epoch == info.Epoch {
		g.broken("the restored drive has the epoch of the old one")
	}

	// Every file and version the restore holds, against what was acknowledged.
	want := map[string]map[int64][32]byte{}
	var last int64
	for _, v := range acked {
		if want[v.path] == nil {
			want[v.path] = map[int64][32]byte{}
		}
		want[v.path][v.rev] = v.sum
	}
	got := map[string]map[int64][32]byte{}
	for path := range want {
		if _, err := drive.Stat(g.ctx, path); api.CodeOf(err) == api.CodeNotFound && err != nil {
			continue
		}
		got[path] = g.versions(drive, path)
		for rev, sum := range got[path] {
			last = max(last, rev)
			if want[path][rev] != sum {
				g.broken("%s version %d is not what was written", path, rev)
			}
		}
	}
	var checked, missing int
	for _, v := range acked {
		if v.rev <= last || v.at.Before(began) {
			checked++
			if got[v.path][v.rev] != v.sum {
				missing++
			}
		}
	}
	if missing > 0 {
		g.broken("%d of %d versions written before the backup are missing or differ", missing, checked)
	}
	for i := range 40 {
		if len(g.versions(drive, fmt.Sprintf("bulk/%02d.bin", i))) != 1 {
			g.broken("bulk/%02d.bin lost its version", i)
		}
	}
	g.note("backup of a server being written to (%d before, %d during, %d after), restore and verify: %d written and 40 bulk versions compared byte for byte, %d missing", before, during, after, checked, missing)

	// The client that was mounted all along.
	check := func(what string, err error) {
		if err != nil {
			g.broken("after the restore, %s: %v", what, err)
		}
	}
	check("what was saved while the server was down did not arrive", onServer(drive, "offline.txt", "saved while the server was down\n"))
	_, err = g.put(drive, "server.txt", 0, []byte("made on the restored server\n"))
	g.must(err)
	check("a change on the server did not reach the mount", eventually(g.ctx, 90*time.Second, fileIs(filepath.Join(mnt, "server.txt"), "made on the restored server\n")))
	save("new.txt", "saved after the restore\n")
	check("a new save did not reach the server", onServer(drive, "new.txt", "saved after the restore\n"))

	// Writer files that changed after the backup must not keep their newer bytes.
	stale := eventually(g.ctx, 60*time.Second, func() error {
		for path := range got {
			e, err := drive.Stat(g.ctx, path)
			if err != nil {
				return err
			}
			local, err := os.ReadFile(filepath.Join(mnt, path))
			if err != nil {
				return err
			}
			if sum := sha256.Sum256(local); sum != got[path][e.Rev] {
				return fmt.Errorf("%s in the mount is not what the server holds", path)
			}
		}
		return nil
	})
	check("the mount shows content the server does not have", stale)
	_, inMount := os.Stat(filepath.Join(mnt, "after.txt"))
	_, atServer := drive.Stat(g.ctx, "after.txt")
	switch {
	case inMount == nil && atServer != nil:
		g.broken("after.txt, saved after the backup, still shows in the mount and is not on the server")
	case inMount == nil:
		g.note("a file saved after the backup was sent again by the mount")
	default:
		g.note("a file saved after the backup is gone from the mount and the server, without a word")
	}
	status := strings.TrimSpace(g.run(laptop, "status"))
	g.Log(status)
	if len(g.failed) == 0 {
		g.note("a mount left running went on: offline save, both directions, new epoch")
	}
	if failed := os.Getenv("BONITO_GATE_UPGRADE_FAILED"); failed != "" {
		g.broken("%s", failed)
	} else {
		g.note("%s", os.Getenv("BONITO_GATE_UPGRADE"))
	}
}
