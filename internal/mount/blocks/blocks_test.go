package blocks

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

var ctx = context.Background()

func block(n int, seed uint64) (string, []byte) {
	data := make([]byte, n)
	r := rand.NewChaCha8([32]byte{byte(seed), byte(seed >> 8), byte(seed >> 16)})
	r.Read(data)
	return api.HashBlock(data), data
}

func give(data []byte, calls *atomic.Int32) Fetch {
	return func(context.Context, string) ([]byte, error) {
		if calls != nil {
			calls.Add(1)
		}
		return data, nil
	}
}

var never Fetch = func(context.Context, string) ([]byte, error) { return nil, errors.New("fetched") }

func open(t testing.TB, dir string, limit int64) *Cache {
	c, err := Open(dir, limit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func read(t *testing.T, c *Cache, hash string, data []byte, fetch Fetch) {
	t.Helper()
	p := make([]byte, len(data))
	if n, err := c.ReadAt(ctx, hash, int64(len(data)), p, 0, fetch); err != nil || n != len(data) || !bytes.Equal(p, data) {
		t.Fatal(n, err)
	}
}

func TestReadAndReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "c")
	c := open(t, dir, 1<<30)
	hash, data := block(1<<20, 1)
	var calls atomic.Int32
	read(t, c, hash, data, give(data, &calls))
	p := make([]byte, 100)
	if n, err := c.ReadAt(ctx, hash, 1<<20, p, 1<<20-10, never); n != 10 || err != io.EOF || !bytes.Equal(p[:10], data[1<<20-10:]) {
		t.Fatal(n, err)
	}
	c.Close()
	c = open(t, dir, 1<<30)
	if !c.Has(hash) || c.Used() != 1<<20 {
		t.Fatal(c.Used())
	}
	read(t, c, hash, data, never)
	// Verified now and pushed out of memory: a short read takes only its range.
	c.large = memory{max: largeMem, at: c.large.at}
	clear(c.large.at)
	if n, err := c.ReadAt(ctx, hash, 1<<20, p, 5000, never); n != 100 || err != nil || !bytes.Equal(p, data[5000:5100]) {
		t.Fatal(n, err)
	}
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	if runtime.GOOS != "windows" {
		for path, perm := range map[string]os.FileMode{dir: 0o700, c.path(hash): 0o600} {
			if info, err := os.Stat(path); err != nil || info.Mode().Perm() != perm {
				t.Fatal(path, info.Mode(), err)
			}
		}
	}
}

func TestOneFetch(t *testing.T) {
	c := open(t, t.TempDir(), 1<<30)
	hash, data := block(1000, 2)
	var calls atomic.Int32
	release := make(chan struct{})
	fetch := func(context.Context, string) ([]byte, error) {
		calls.Add(1)
		<-release
		return data, nil
	}
	first, cancel := context.WithCancel(ctx)
	gone := make(chan error)
	go func() {
		_, err := c.ReadAt(first, hash, 1000, make([]byte, 1000), 0, fetch)
		gone <- err
	}()
	for calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() { read(t, c, hash, data, fetch) })
	}
	cancel()
	if err := <-gone; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
}

// The client ends a fetch that brings nothing. One that is only slow may take
// longer than any limit here.
func TestFetchHasNoDeadline(t *testing.T) {
	c := open(t, t.TempDir(), 1<<30)
	hash, data := block(1000, 2)
	read(t, c, hash, data, func(ctx context.Context, _ string) ([]byte, error) {
		if at, ok := ctx.Deadline(); ok {
			t.Errorf("a fetch has to end in %s", time.Until(at))
		}
		return data, nil
	})
}

func TestWrongBytes(t *testing.T) {
	c := open(t, t.TempDir(), 1<<30)
	hash, data := block(100, 3)
	for _, bad := range [][]byte{data[:99], make([]byte, 100)} {
		if n, err := c.ReadAt(ctx, hash, 100, make([]byte, 100), 0, give(bad, nil)); err == nil || n != 0 || c.Has(hash) {
			t.Fatal(n, err)
		}
	}
	read(t, c, hash, data, give(data, nil))
	for _, bad := range []string{"", "../../etc/passwd", hash[:63] + "G"} {
		if _, err := c.ReadAt(ctx, bad, 1, make([]byte, 1), 0, never); err == nil {
			t.Fatal(bad)
		}
		if c.Put(bad, data) == nil {
			t.Fatal(bad)
		}
	}
}

func TestDamaged(t *testing.T) {
	for _, damage := range []func([]byte) []byte{
		func(b []byte) []byte { return b[:len(b)/2] },
		func(b []byte) []byte { b[7] ^= 1; return b },
	} {
		dir := t.TempDir()
		c := open(t, dir, 1<<30)
		hash, data := block(500<<10, 4)
		if err := c.Put(hash, data); err != nil {
			t.Fatal(err)
		}
		c.Close()
		if err := os.WriteFile(c.path(hash), damage(bytes.Clone(data)), 0o600); err != nil {
			t.Fatal(err)
		}
		c = open(t, dir, 1<<30)
		var calls atomic.Int32
		read(t, c, hash, data, give(data, &calls))
		if on, err := os.ReadFile(c.path(hash)); calls.Load() != 1 || err != nil || !bytes.Equal(on, data) || c.Used() != int64(len(data)) {
			t.Fatal(calls.Load(), err, c.Used())
		}
	}
}

func TestLimitAndOrder(t *testing.T) {
	dir := t.TempDir()
	c := open(t, dir, 300_000)
	var hashes []string
	for i := range 3 {
		hash, data := block(100_000, uint64(10+i))
		c.Put(hash, data)
		old := time.Now().Add(time.Duration(i-10) * time.Hour)
		os.Chtimes(c.path(hash), old, old)
		hashes = append(hashes, hash)
	}
	c.Close()
	c = open(t, dir, 300_000)
	_, data := block(100_000, 10)
	read(t, c, hashes[0], data, never) // The oldest is now the newest, on disk too.
	if info, _ := os.Stat(c.path(hashes[0])); time.Since(info.ModTime()) > time.Minute {
		t.Fatal("not touched")
	}
	hash, data := block(100_000, 20)
	c.Put(hash, data)
	if c.Used() != 300_000 || !c.Has(hash) || c.disk[hashes[1]] != nil || c.disk[hashes[0]] == nil {
		t.Fatal(c.Used())
	}
	if _, err := os.Stat(c.path(hashes[1])); err == nil {
		t.Fatal("file kept")
	}
	big, bigData := block(500_000, 21)
	read(t, c, big, bigData, give(bigData, nil))
	if c.Used() != 300_000 || c.disk[big] != nil {
		t.Fatal(c.Used())
	}
	c.Close()
	if c = open(t, dir, 150_000); c.Used() != 100_000 {
		t.Fatal(c.Used())
	}
}

func TestLeftovers(t *testing.T) {
	dir := t.TempDir()
	c := open(t, dir, 1<<20)
	c.Close()
	left := filepath.Join(c.tmp(), "block-123")
	if err := os.WriteFile(left, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	c = open(t, dir, 1<<20)
	if _, err := os.Stat(left); err == nil || c.Used() != 0 {
		t.Fatal("kept")
	}
}

func TestCannotWrite(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("folder modes do not stop writes")
	}
	c := open(t, t.TempDir(), 1<<20)
	os.Chmod(c.tmp(), 0o500)
	defer os.Chmod(c.tmp(), 0o700)
	hash, data := block(100_000, 30)
	var calls atomic.Int32
	read(t, c, hash, data, give(data, &calls))
	read(t, c, hash, data, give(data, &calls))
	if calls.Load() != 1 || c.Used() != 0 {
		t.Fatal(calls.Load(), c.Used())
	}
	other, more := block(100_000, 31)
	if c.Put(other, more) == nil || c.Used() != 0 {
		t.Fatal("no error")
	}
	read(t, c, other, more, never)
}

func TestPrefetch(t *testing.T) {
	c := open(t, t.TempDir(), 1<<30)
	var running, peak, calls atomic.Int32
	release := make(chan struct{})
	for i := range 200 {
		if i == prefetchers { // now each of the others waits or is dropped
			for running.Load() < prefetchers {
				time.Sleep(time.Millisecond)
			}
		}
		hash, data := block(10, uint64(100+i))
		c.Prefetch(hash, 10, func(context.Context, string) ([]byte, error) {
			calls.Add(1)
			now := running.Add(1)
			for old := peak.Load(); now > old && !peak.CompareAndSwap(old, now); old = peak.Load() {
			}
			<-release
			running.Add(-1)
			return data, nil
		})
	}
	close(release)
	const taken = prefetchers + prefetchRoom
	for until := time.Now().Add(time.Minute); c.Used() < taken*10 && time.Now().Before(until); {
		time.Sleep(time.Millisecond)
	}
	c.Close()
	if n := calls.Load(); peak.Load() != prefetchers || n != taken || c.Used() != taken*10 {
		t.Fatal(peak.Load(), n, c.Used())
	}
}

func TestConcurrentSmallLimit(t *testing.T) {
	c := open(t, t.TempDir(), 10_000)
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for i := range 100 {
				hash, data := block(1000, uint64((w+i)%20))
				read(t, c, hash, data, give(data, nil))
				if i%7 == 0 {
					c.Put(hash, data)
				}
			}
		})
	}
	wg.Wait()
	if c.Used() > 10_000 {
		t.Fatal(c.Used())
	}
}

func bench(b *testing.B, count, size, piece int) {
	c := open(b, b.TempDir(), 1<<30)
	hashes := make([]string, count)
	for i := range hashes {
		hash, data := block(size, uint64(i))
		hashes[i] = hash
		if err := c.Put(hash, data); err != nil {
			b.Fatal(err)
		}
	}
	p := make([]byte, piece)
	b.SetBytes(int64(piece))
	b.ResetTimer()
	for i := range b.N {
		per := size / piece
		if _, err := c.ReadAt(ctx, hashes[i/per%count], int64(size), p, int64(i%per*piece), never); err != nil {
			b.Fatal(err)
		}
	}
}

// Four blocks stay in memory, forty come from disk every time.
func BenchmarkLargeHot(b *testing.B)  { bench(b, 4, 4<<20, 128<<10) }
func BenchmarkLargeCold(b *testing.B) { bench(b, 40, 4<<20, 128<<10) }
func BenchmarkLargeRandom4K(b *testing.B) {
	bench(b, 40, 4<<20, 4<<10)
}
func BenchmarkSmall(b *testing.B)         { bench(b, 10_000, 4<<10, 4<<10) }
func BenchmarkSmallFromDisk(b *testing.B) { bench(b, 20_000, 4<<10, 4<<10) }

func BenchmarkOpen100000(b *testing.B) {
	dir := b.TempDir()
	c := open(b, dir, 1<<30)
	for i := range 100_000 {
		hash, data := block(16, uint64(i))
		if err := c.write(hash, data); err != nil {
			b.Fatal(err)
		}
	}
	c.Close()
	b.ResetTimer()
	for b.Loop() {
		c = open(b, dir, 1<<30)
		if c.Used() != 1_600_000 {
			b.Fatal(c.Used())
		}
		c.Close()
	}
}

func TestGather(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "c")
	c := open(t, dir, 1<<30)
	var want []Block
	content := map[string][]byte{}
	for i := range 8 {
		hash, data := block(1000+i, uint64(i))
		want, content[hash] = append(want, Block{hash, int64(len(data))}), data
	}
	c.Put(want[0].Hash, content[want[0].Hash])
	asked, answer, done := make(chan []string, 1), make(chan bool), make(chan error, 1)
	many := func(_ context.Context, hashes []string) ([][]byte, error) {
		asked <- hashes
		<-answer
		// One is not there, one is damaged, and the last ones are left out.
		out := [][]byte{nil, []byte("other")}
		for _, hash := range hashes[2:5] {
			out = append(out, content[hash])
		}
		return out, nil
	}
	if n := c.Gather(want, many, func(err error) { done <- err }); n != 7 {
		t.Fatal(n)
	}
	if got := <-asked; len(got) != 7 || got[0] != want[1].Hash {
		t.Fatal(got)
	}
	if n := c.Gather(want, many, nil); n != 0 {
		t.Fatal("asked twice for", n)
	}
	var alone atomic.Int32
	var wg sync.WaitGroup
	for _, b := range want {
		wg.Go(func() { read(t, c, b.Hash, content[b.Hash], give(content[b.Hash], &alone)) })
	}
	time.Sleep(20 * time.Millisecond)
	if alone.Load() != 0 {
		t.Error("a reader did not wait")
	}
	close(answer)
	wg.Wait()
	if err := <-done; err != nil || alone.Load() != 4 {
		t.Error(err, alone.Load())
	}
	c.Close()
	c = open(t, dir, 1<<30)
	for _, b := range want {
		read(t, c, b.Hash, content[b.Hash], never)
	}
}

func putPacked(t *testing.T, c *Cache, seed uint64) string {
	t.Helper()
	hash, data := block(1000, seed)
	if err := c.Put(hash, data); err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestPackedOrderWhenClockRepeats(t *testing.T) {
	dir := t.TempDir()
	c := open(t, dir, 3000)
	first, second := putPacked(t, c, 1), putPacked(t, c, 2)
	// Use the same time for both touches, ahead of the clock so the
	// intervening write can't rely on time advancing across the reopen.
	at := time.Now().Add(time.Hour)
	c.pack.touch(second, at)
	c.Close()

	c = open(t, dir, 3000)
	third := putPacked(t, c, 3)
	c.pack.touch(first, at)
	c.Close()

	c = open(t, dir, 2000)
	if c.Has(second) || !c.Has(third) || !c.Has(first) {
		t.Fatal("expected the first touch to be evicted before the new block")
	}
	c.SetLimit(1000)
	if c.Has(third) || !c.Has(first) {
		t.Fatal("expected the last touch to survive")
	}
}

func TestPackedReinsert(t *testing.T) {
	dir := t.TempDir()
	c := open(t, dir, 1000)
	first := putPacked(t, c, 1)
	c.pack.touch(first, time.Now())
	second := putPacked(t, c, 2) // evicts first
	c.SetLimit(2000)
	putPacked(t, c, 1)
	c.Close()

	c = open(t, dir, 1000)
	if !c.Has(first) || c.Has(second) {
		t.Fatal("a queued touch made the reinserted block older")
	}
}

func TestSmallBlocks(t *testing.T) {
	dir := t.TempDir()
	c := open(t, dir, 300_000)
	var hashes []string
	content := map[string][]byte{}
	for i := range 300 {
		hash, data := block(1000, uint64(i))
		c.Put(hash, data)
		hashes, content[hash] = append(hashes, hash), data
	}
	for i := range 100 {
		c.disk[hashes[i]].Value.(*entry).touched = time.Now().Add(-2 * touchEvery)
		read(t, c, hashes[i], content[hashes[i]], never)
	}
	c.Close()

	c = open(t, dir, 300_000)
	if len(c.disk) != 300 || c.Used() != 300_000 {
		t.Fatal(len(c.disk), c.Used())
	}
	for i := 300; i < 400; i++ {
		hash, data := block(1000, uint64(i))
		c.Put(hash, data)
	}
	c.Close()

	c = open(t, dir, 300_000)
	if len(c.disk) != 300 || c.Used() != 300_000 {
		t.Fatal(len(c.disk), c.Used())
	}
	for i, hash := range hashes {
		if kept := i < 100 || i >= 200; c.Has(hash) != kept {
			t.Fatalf("block %d: kept %v", i, !kept)
		}
	}
	var count int
	if err := c.pack.db.QueryRow(`SELECT count(*) FROM blocks`).Scan(&count); err != nil || count != 300 {
		t.Fatal(count, err)
	}
	if _, err := c.pack.db.Exec(`UPDATE blocks SET data = zeroblob(1000) WHERE n = ?`, c.disk[hashes[0]].Value.(*entry).at); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	read(t, c, hashes[0], content[hashes[0]], give(content[hashes[0]], &calls))
	read(t, c, hashes[1], content[hashes[1]], never)
	if calls.Load() != 1 || c.Used() != 300_000 {
		t.Fatal(calls.Load(), c.Used())
	}
	c.Close()

	if err := os.WriteFile(filepath.Join(dir, packFile), []byte("not a database, and long enough to be read as one"), 0o600); err != nil {
		t.Fatal(err)
	}
	c = open(t, dir, 300_000)
	if c.Used() != 0 {
		t.Fatal(c.Used())
	}
	read(t, c, hashes[0], content[hashes[0]], give(content[hashes[0]], nil))
}
