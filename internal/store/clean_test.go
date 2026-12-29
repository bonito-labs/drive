package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// owned opens a store with one drive, its owner's account and that drive.
func owned(t testing.TB, dir string, now func() time.Time) (*Store, *Account, api.Drive) {
	t.Helper()
	s := open(t, dir)
	if now != nil {
		s.now = now
	}
	made, err := s.Setup(bg, "Ada", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Account(made.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	info, err := a.CreateDrive(bg, "Work")
	if err != nil {
		t.Fatal(err)
	}
	d, err := a.Open(bg, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	return s, a, d
}

func noise(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func send(t testing.TB, d api.Drive, data []byte) *api.Content {
	t.Helper()
	c, err := api.Upload(bg, d, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func save(t testing.TB, d api.Drive, p string, base int64, c *api.Content) api.Entry {
	t.Helper()
	r, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: p, Base: base, Content: c}}})
	if err != nil {
		t.Fatal(err)
	}
	return r.Results[0].Entry
}

func reads(t testing.TB, d api.Drive, id string, rev int64, want []byte) {
	t.Helper()
	got, err := apitest.ReadAll(bg, d, id, rev)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s at %d has other content", id, rev)
	}
}

func TestCleanRemovesOnlyWhatNobodyUses(t *testing.T) {
	c := &clock{at: time.Now()}
	dir := t.TempDir()
	s, _, d := owned(t, dir, c.now)
	defer s.Close()
	old, now, gone, small := noise(200<<10), noise(200<<10), noise(200<<10), noise(100)
	first := save(t, d, "a.bin", 0, send(t, d, old))
	second := save(t, d, "a.bin", first.Rev, send(t, d, now))
	waiting := send(t, d, gone)
	if err := d.PutBlock(bg, api.HashBlock(small), small); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Commit(bg, api.CommitRequest{Key: "bye", Ops: []api.Op{{Kind: api.OpDelete, ID: first.ID, Base: second.Rev}}}); err != nil {
		t.Fatal(err)
	}
	orphan := noise(100 << 10)
	if err := s.blobs.Put(bg, api.HashBlock(orphan), orphan); err != nil {
		t.Fatal(err)
	}

	if done, err := s.Clean(bg); err != nil || done.Blocks != 1 {
		t.Fatalf("first clean-up: %+v, %v; want only the orphan gone", done, err)
	}
	if missing, err := d.MissingBlocks(bg, waiting.Blocks); err != nil || len(missing) != 0 {
		t.Fatalf("a block just sent is gone: %v, %v", missing, err)
	}
	c.add(uploadLife + time.Hour)
	if done, err := s.Clean(bg); err != nil || done.Blocks != 2 {
		t.Fatalf("second clean-up: %+v, %v; want the two unused blocks gone", done, err)
	}
	if missing, err := d.MissingBlocks(bg, waiting.Blocks); err != nil || len(missing) != 1 {
		t.Fatalf("an old unused block is still there: %v, %v", missing, err)
	}
	reads(t, d, first.ID, first.Rev, old)
	reads(t, d, first.ID, second.Rev, now)
	if got, err := s.Verify(bg, true); err != nil || len(got.Problems) > 0 {
		t.Fatalf("verify: %+v, %v", got, err)
	}
}

func checkClose(t testing.TB, c io.Closer) {
	t.Helper()
	if err := c.Close(); err != nil {
		t.Error(err)
	}
}

func TestCleanCountsOnlyRemovedFiles(t *testing.T) {
	c := &clock{at: time.Now()}
	s, _, d := owned(t, t.TempDir(), c.now)
	defer checkClose(t, s)
	disk := s.blobs.(*Disk)
	missing := send(t, d, noise(90<<10))
	if err := disk.Delete(bg, missing.Blocks[0]); err != nil {
		t.Fatal(err)
	}
	c.add(uploadLife + time.Hour)
	if done, err := s.Clean(bg); err != nil || done != (Cleaned{}) {
		t.Fatalf("counted a missing file: %+v, %v", done, err)
	}

	// A nonempty directory in place of an orphan cannot be removed.
	path := disk.file(missing.Blocks[0])
	if err := os.MkdirAll(filepath.Join(path, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if done, err := s.Clean(bg); err == nil || done != (Cleaned{}) {
		t.Fatalf("failed removal: %+v, %v", done, err)
	}
}

func TestCleanWhileReading(t *testing.T) {
	c := &clock{at: time.Now()}
	s, _, d := owned(t, t.TempDir(), c.now)
	defer checkClose(t, s)
	old, again, other := noise(90<<10), noise(100<<10), noise(110<<10)
	gone := send(t, d, old)
	kept := send(t, d, again)
	send(t, d, other)
	clean := func(blocks, size int) {
		t.Helper()
		if done, err := s.Clean(bg); err != nil || done.Blocks != blocks || done.Bytes != int64(size) {
			t.Fatalf("cleaned %+v, %v; want %d blocks of %d bytes total", done, err, blocks, size)
		}
	}
	download := func(data []byte) func() {
		t.Helper()
		r, err := d.ReadBlock(bg, api.HashBlock(data), 0, -1)
		if err != nil {
			t.Fatal(err)
		}
		return func() {
			defer checkClose(t, r)
			if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, data) {
				t.Errorf("download of %d bytes changed during cleanup: %v", len(data), err)
			}
		}
	}
	func() {
		defer download(old)()
		defer download(again)()
		download(old)() // One of two readers of this block finishes early.
		c.add(uploadLife + time.Hour)
		if runtime.GOOS == "windows" {
			clean(1, len(other))
		} else {
			clean(3, len(old)+len(again)+len(other))
		}
		if err := d.PutBlock(bg, kept.Blocks[0], again); err != nil {
			t.Fatal(err)
		}
	}()
	if runtime.GOOS == "windows" {
		clean(1, len(old))
	} else {
		clean(0, 0)
	}
	if there, err := s.blobs.Has(bg, gone.Blocks[0], gone.Size); err != nil || there {
		t.Fatalf("old block left on disk: %v, %v", there, err)
	}
	e := save(t, d, "again.bin", 0, kept)
	reads(t, d, e.ID, e.Rev, again)
}

// TestCleanWhileSending sends the same blocks again and again while they are
// being cleaned up: whoever got an answer must be able to commit.
func TestCleanWhileSending(t *testing.T) {
	t.Parallel()
	c := &clock{at: time.Now()}
	s, _, d := owned(t, t.TempDir(), c.now)
	defer checkClose(t, s)
	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stop()
	data := noise(100 << 10)
	hash := api.HashBlock(data)
	probe := func() error {
		r, err := s.blobs.Get(bg, hash, 0, 1)
		if err == nil {
			checkClose(t, r)
		}
		return err
	}
	wg.Go(func() {
		for ctx.Err() == nil {
			if err := s.write(bg, func(t *txn) error { return t.exec(`DELETE FROM uploads`) }); err != nil {
				t.Error(err)
				return
			}
			if _, err := s.Clean(ctx); err != nil && !errors.Is(err, ctx.Err()) {
				t.Error(err)
			}
		}
	})
	for ctx.Err() == nil {
		if err := d.PutBlock(bg, hash, data); err != nil {
			t.Fatal(err)
		}
		if probe() == nil {
			continue
		}
		// On Windows an open can fail while cleanup is deleting the file.
		// Check the record and the file together once cleanup has let go.
		unlock := s.stripe(hash)
		known, kerr := s.knows(bg, hash)
		err := probe()
		unlock()
		if kerr != nil {
			t.Fatal(kerr)
		}
		if err != nil && (known || !errors.Is(err, os.ErrNotExist)) {
			t.Fatalf("cannot open block under lock (on record: %t): %v", known, err)
		}
	}
}

func TestBackupAndRestore(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	big, small := noise(5<<20), []byte("hello\n")
	one := save(t, d, "big.bin", 0, send(t, d, big))
	two := save(t, d, "notes/a.md", 0, send(t, d, small))
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				save(t, d, fmt.Sprintf("busy/%d", i), 0, &api.Content{Size: 1, Inline: []byte("x")})
			}
		}
	})
	dir := filepath.Join(t.TempDir(), "backup")
	first, err := s.Backup(bg, dir, false)
	if err != nil || first.Copied != 2 {
		t.Fatalf("%+v, %v", first, err)
	}
	save(t, d, "later.bin", 0, send(t, d, noise(100<<10)))
	again, err := s.Backup(bg, dir, false)
	close(stop)
	wg.Wait()
	if err != nil || again.Copied != 1 || again.Blocks != 3 {
		t.Fatalf("a second backup should copy one new block: %+v, %v", again, err)
	}
	if _, err := s.Backup(bg, s.dir, false); err == nil {
		t.Fatal("backed up into the server's own folder")
	}

	r := open(t, dir)
	defer r.Close()
	if got, err := r.Verify(bg, true); err != nil || len(got.Problems) > 0 {
		t.Fatalf("verify: %+v, %v", got, err)
	}
	info, _ := d.Info(bg)
	b := &Account{s: r, token: a.token}
	restored, err := b.Open(bg, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	reads(t, restored, one.ID, 0, big)
	reads(t, restored, two.ID, 0, small)
	now, err := restored.Info(bg)
	if err != nil || now.Epoch == info.Epoch || now.Epoch == "" {
		t.Fatalf("epoch %q after a restore, was %q: %v", now.Epoch, info.Epoch, err)
	}
	if _, err := s.Backup(bg, dir, false); err == nil {
		t.Fatal("wrote a backup over a running server")
	}
}

func TestVerifyFindsDamage(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	c := send(t, d, noise(3*api.BlockSize))
	save(t, d, "big.bin", 0, c)
	disk := s.blobs.(*Disk)
	if err := os.Remove(disk.file(c.Blocks[0])); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(disk.file(c.Blocks[1]), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteAt([]byte("damage"), 1000)
	f.Close()
	got, err := s.Verify(bg, false)
	if err != nil || len(got.Problems) != 1 || !strings.Contains(got.Problems[0], c.Blocks[0]) {
		t.Fatalf("%+v, %v", got, err)
	}
	got, err = s.Verify(bg, true)
	if err != nil || len(got.Problems) != 2 || !strings.Contains(strings.Join(got.Problems, " "), c.Blocks[1]) {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestPurgeKeepsOtherDrives(t *testing.T) {
	c := &clock{at: time.Now()}
	s, a, d := owned(t, t.TempDir(), c.now)
	defer s.Close()
	shared, alone := noise(100<<10), noise(100<<10)
	other, err := a.CreateDrive(bg, "Other")
	if err != nil {
		t.Fatal(err)
	}
	o, err := a.Open(bg, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	kept := save(t, o, "kept.bin", 0, send(t, o, shared))
	save(t, d, "a.bin", 0, send(t, d, shared))
	save(t, d, "b.bin", 0, send(t, d, alone))
	info, _ := d.Info(bg)
	if _, _, err := s.Purge(bg, info.ID); api.CodeOf(err) != api.CodeInvalid {
		t.Fatalf("purged a drive in use: %v", err)
	}
	if err := a.DeleteDrive(bg, "Work"); err != nil {
		t.Fatal(err)
	}
	if freed, later, err := s.Purge(bg, info.ID); err != nil || later || freed.Blocks != 1 || freed.Bytes != 100<<10 {
		t.Fatalf("%+v, %v, %v", freed, later, err)
	}
	if there, err := s.blobs.Has(bg, api.HashBlock(alone), 100<<10); there || err != nil {
		t.Fatalf("the block is still there, %v", err)
	}
	reads(t, o, kept.ID, 0, shared)
}

// A purge gives the room of many small files back to the disk, also when
// another process asks for it, as bonito admin purge does.
func TestPurgeFreesSpaceAtOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, a, _ := owned(t, dir, nil)
	defer func() { s.Close() }()
	pages := func(s *Store) (n int64) {
		t.Helper()
		if err := s.db.QueryRowContext(bg, `PRAGMA page_count`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	empty := pages(s)
	fill := func(name string) string {
		t.Helper()
		info, err := a.CreateDrive(bg, name)
		if err != nil {
			t.Fatal(err)
		}
		d, err := a.Open(bg, info.ID)
		if err != nil {
			t.Fatal(err)
		}
		req := api.CommitRequest{Key: api.NewKey()}
		for i := range 500 {
			data := noise(8 << 10)
			req.Ops = append(req.Ops, api.Op{Kind: api.OpPut, Path: strconv.Itoa(i), Content: &api.Content{Size: int64(len(data)), Inline: data}})
		}
		if _, err := d.Commit(bg, req); err != nil {
			t.Fatal(err)
		}
		save(t, d, "large", 0, send(t, d, noise(100<<10)))
		if err := a.DeleteDrive(bg, info.ID); err != nil {
			t.Fatal(err)
		}
		return info.ID
	}
	purge := func(by *Store, id string, wantLater bool) {
		t.Helper()
		freed, later, err := by.Purge(bg, id)
		if err != nil || later != wantLater || !later && freed.Blocks != 501 {
			t.Fatalf("%+v, %v, %v", freed, later, err)
		}
		for wait := time.Now(); pages(by) > empty+300; time.Sleep(20 * time.Millisecond) {
			if !later || time.Since(wait) > time.Minute {
				t.Fatalf("%d pages, %d before", pages(by), empty)
			}
		}
	}
	purge(s, fill("here"), false)
	beside, err := Attach(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	purge(beside, fill("beside"), true)
	beside.Close()
	id := fill("stopped")
	s.Close()
	alone, err := Attach(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	purge(alone, id, false)
	alone.Close()
	s = open(t, dir)
	if c, err := s.Verify(bg, true); err != nil || len(c.Problems) > 0 {
		t.Fatalf("%+v, %v", c, err)
	}
}

func TestSecondServerIsRefused(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	defer s.Close()
	if _, err := Open(dir, Options{}); err == nil {
		t.Fatal("two servers opened one folder")
	}
}

func TestNewerDataIsRefused(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	if err := s.write(bg, func(t *txn) error { _, err := t.c.ExecContext(bg, `PRAGMA user_version = 999`); return err }); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(dir, Options{}); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("opened data from the future: %v", err)
	}
}
