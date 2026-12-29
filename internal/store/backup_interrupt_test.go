package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// brokenBlobs calls stop before each read.
type brokenBlobs struct {
	Blobs
	reads atomic.Int64
	stop  func(read int64) error
}

func (b *brokenBlobs) Get(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	if err := b.stop(b.reads.Add(1)); err != nil {
		return nil, err
	}
	return b.Blobs.Get(ctx, hash, offset, length)
}

func leaveFile(t *testing.T, data []byte, name ...string) {
	t.Helper()
	path := filepath.Join(name...)
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, data, 0o600)); err != nil {
		t.Fatal(err)
	}
}

func putBeside(t *testing.T, dir, whose string) {
	t.Helper()
	for _, name := range beside {
		leaveFile(t, []byte(whose+" "+name), dir, name)
	}
}

func hasBeside(t *testing.T, dir, whose string) {
	t.Helper()
	hasServerFiles(t, dir, whose, whose)
}

func hasServerFiles(t *testing.T, dir, label, pair string) {
	t.Helper()
	for _, name := range beside {
		whose := pair
		if name == "name" {
			whose = label
		}
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != whose+" "+name {
			t.Errorf("wrong %s for %s: %v", name, whose, err)
		}
	}
}

// restores checks that a backup restores to a sound server with these files.
func restores(t *testing.T, dir, whose string, a *Account, drive string, files map[string][]byte) {
	t.Helper()
	to := filepath.Join(t.TempDir(), "new")
	if lost, err := Restore(bg, dir, to, RestoreOptions{}); err != nil || lost != 0 {
		t.Fatal("restore:", lost, err)
	}
	hasBeside(t, to, whose)
	r := open(t, to)
	defer r.Close()
	sound(t, r)
	d, err := (&Account{s: r, token: a.token}).Open(bg, drive)
	if err != nil {
		t.Fatal(err)
	}
	for id, data := range files {
		reads(t, d, id, 0, data)
	}
}

func TestBackupStopsWhenCancelled(t *testing.T) {
	const blocks = 12
	for _, c := range []struct {
		at    int64 // the read that cancels, 0 for before the call
		check bool
	}{{0, false}, {1, false}, {1, true}, {blocks, false}} {
		for _, later := range []bool{false, true} {
			t.Run(fmt.Sprintf("read %d check %v later %v", c.at, c.check, later), func(t *testing.T) {
				s, a, d := owned(t, t.TempDir(), nil)
				defer s.Close()
				info, _ := d.Info(bg)
				dir := filepath.Join(t.TempDir(), "backup")
				files := map[string][]byte{}
				add := func(name string, n int) {
					data := noise(n)
					files[save(t, d, name, 0, send(t, d, data)).ID] = data
				}
				identity := "later"
				if later {
					add("old", 100<<10)
					identity = "earlier"
					putBeside(t, s.dir, identity)
					if _, err := s.Backup(bg, dir, false); err != nil {
						t.Fatal(err)
					}
				}
				before, _ := os.ReadFile(filepath.Join(dir, databaseFile))
				for i := range blocks {
					add(fmt.Sprint(i), api.MaxInline+1)
				}
				putBeside(t, s.dir, identity)

				ctx, cancel := context.WithCancel(bg)
				defer cancel()
				disk := s.blobs
				broken := &brokenBlobs{Blobs: disk, stop: func(read int64) error {
					if read == c.at {
						cancel()
					}
					return nil
				}}
				s.blobs = broken
				if c.at == 0 {
					cancel()
				}
				if _, err := s.Backup(ctx, dir, c.check); err == nil {
					t.Error("a cancelled backup went on to the end")
				}
				s.blobs = disk
				if n := broken.reads.Load(); c.at == 1 && n > 4 {
					t.Errorf("read %d blocks after it was cancelled at the first", n)
				}
				if after, _ := os.ReadFile(filepath.Join(dir, databaseFile)); string(after) != string(before) {
					t.Error("the earlier database was replaced")
				}
				if later {
					hasBeside(t, dir, "earlier")
				}

				if _, err := s.Backup(bg, dir, c.check); err != nil {
					t.Fatal("again:", err)
				}
				restores(t, dir, identity, a, info.ID, files)
			})
		}
	}
}

// The folder is what a kill leaves of a first backup.
func TestBackupAgainAfterAKill(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	putBeside(t, s.dir, "only")
	info, _ := d.Info(bg)
	big := noise(200 << 10)
	content := send(t, d, big)
	files := map[string][]byte{save(t, d, "big", 0, content).ID: big}
	made := filepath.Join(t.TempDir(), "made")
	if _, err := s.Backup(bg, made, false); err != nil {
		t.Fatal(err)
	}
	whole, err := os.ReadFile(filepath.Join(made, databaseFile))
	if err != nil {
		t.Fatal(err)
	}
	fresh := databaseFile + ".new"
	for name, leave := range map[string]func(t *testing.T, dir string){
		"only the lock": func(*testing.T, string) {},
		"half a database": func(t *testing.T, dir string) {
			leaveFile(t, nil, dir, "blocks", "tmp", "block1")
			leaveFile(t, whole[:len(whole)/2+17], dir, fresh)
			leaveFile(t, noise(4096), dir, fresh+"-journal")
		},
		"half a block": func(t *testing.T, dir string) {
			leaveFile(t, big[:1000], dir, "blocks", "tmp", "block1")
			leaveFile(t, big[:1000], (&Disk{dir: filepath.Join(dir, "blocks")}).file(content.Blocks[0]))
			leaveFile(t, whole, dir, fresh)
			leaveFile(t, noise(4096), dir, fresh+"-wal")
		},
		"all but the last step": func(t *testing.T, dir string) {
			if err := os.CopyFS(filepath.Join(dir, "blocks"), os.DirFS(filepath.Join(made, "blocks"))); err != nil {
				t.Fatal(err)
			}
			leaveFile(t, whole, dir, fresh)
			leaveFile(t, []byte("half"), dir, "beside.new", "tls.key.1")
			leaveFile(t, []byte("only name"), dir, "name")
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "backup")
			leaveFile(t, nil, dir, "lock")
			leave(t, dir)
			before := filesIn(t, dir)
			delete(before, (&Disk{dir: filepath.Join(dir, "blocks")}).file(content.Blocks[0]))
			to := filepath.Join(t.TempDir(), "new")
			if _, err := Restore(bg, dir, to, RestoreOptions{}); err == nil || !strings.Contains(err.Error(), "there is no backup in") {
				t.Fatal("restored half a backup:", err)
			}
			if _, err := s.Backup(bg, dir, false); err != nil {
				t.Fatal("again:", err)
			}
			// The interrupted run's old staging names are indistinguishable
			// from someone else's files.
			checkBackupFiles(t, dir, before)
			restores(t, dir, "only", a, info.ID, files)
		})
	}
}

// Another server's backup fails in the folder of an earlier one, on which a
// server ran and was killed.
func TestFailedBackupKeepsTheEarlierOne(t *testing.T) {
	inTheWay := func(t *testing.T, name string) (undo func()) {
		t.Helper()
		data, _ := os.ReadFile(name)
		if err := errors.Join(removeAll(name), os.Mkdir(name, 0o700)); err != nil {
			t.Fatal(err)
		}
		return func() {
			if err := os.Remove(name); err != nil {
				t.Fatal(err)
			}
			if data != nil {
				leaveFile(t, data, name)
			}
		}
	}
	for name, spoil := range map[string]func(t *testing.T, s *Store, dir string) (undo func()){
		"a block": func(t *testing.T, s *Store, dir string) func() {
			disk := s.blobs
			s.blobs = &brokenBlobs{Blobs: disk, stop: func(int64) error { return errors.New("broken") }}
			return func() { s.blobs = disk }
		},
		"the certificate's key": func(t *testing.T, s *Store, dir string) func() {
			return inTheWay(t, filepath.Join(s.dir, "tls.key"))
		},
		"the log of the earlier one": func(t *testing.T, s *Store, dir string) func() {
			return inTheWay(t, filepath.Join(dir, databaseFile+"-shm"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			old, a, d := owned(t, t.TempDir(), nil)
			defer old.Close()
			putBeside(t, old.dir, "earlier")
			info, _ := d.Info(bg)
			big, small := noise(100<<10), []byte("in the log")
			files := map[string][]byte{save(t, d, "big", 0, send(t, d, big)).ID: big}
			made, dir := filepath.Join(t.TempDir(), "made"), filepath.Join(t.TempDir(), "backup")
			if _, err := old.Backup(bg, made, false); err != nil {
				t.Fatal(err)
			}
			ran := open(t, made)
			defer ran.Close()
			on, err := (&Account{s: ran, token: a.token}).Open(bg, info.ID)
			if err != nil {
				t.Fatal(err)
			}
			files[save(t, on, "small", 0, send(t, on, small)).ID] = small
			if err := os.CopyFS(filepath.Join(dir, "blocks"), os.DirFS(filepath.Join(made, "blocks"))); err != nil {
				t.Fatal(err)
			}
			for _, name := range append([]string{databaseFile, databaseFile + "-wal"}, beside...) {
				if err := copyFile(filepath.Join(made, name), filepath.Join(dir, name)); err != nil {
					t.Fatal(err)
				}
			}
			if info, err := os.Stat(filepath.Join(dir, databaseFile+"-wal")); err != nil || info.Size() == 0 {
				t.Fatal("the earlier backup has no log:", err)
			}

			s, b, e := owned(t, t.TempDir(), nil)
			defer s.Close()
			putBeside(t, s.dir, "earlier") // exercise the failed copy with the same server files
			next, _ := e.Info(bg)
			other := noise(100 << 10)
			id := save(t, e, "other", 0, send(t, e, other)).ID
			before := filesIn(t, dir)
			if _, err := s.Backup(bg, dir, false); err == nil || !strings.Contains(err.Error(), "-wal") {
				t.Fatal("overwrote the earlier server's log:", err)
			}
			checkBackupFiles(t, dir, before)
			restores(t, dir, "earlier", a, info.ID, files)
			// Only the earlier server should settle its own log.
			open(t, dir).Close()
			undo := spoil(t, s, dir)
			if _, err := s.Backup(bg, dir, false); err == nil {
				t.Fatal("it did not fail")
			}
			restores(t, dir, "earlier", a, info.ID, files)

			undo()
			putBeside(t, s.dir, "later")
			refuseBackupIdentityChange(t, s, dir)
			restores(t, dir, "earlier", a, info.ID, files)
			dir = t.TempDir()
			if _, err := s.Backup(bg, dir, false); err != nil {
				t.Fatal("again:", err)
			}
			restores(t, dir, "later", b, next.ID, map[string][]byte{id: other})
		})
	}
}
