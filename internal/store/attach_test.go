package store

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestAttachBesideAServer(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	if err := os.WriteFile(filepath.Join(s.dir, "tls.key"), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	big := noise(300 << 10)
	one := save(t, d, "big.bin", 0, send(t, d, big))
	side, err := Attach(s.dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer side.Close()
	if got, err := side.Verify(bg, true); err != nil || len(got.Problems) > 0 || got.Versions != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	people, err := side.People(bg)
	if err != nil || len(people) != 1 {
		t.Fatal(people, err)
	}
	token, err := side.Issue(bg, people[0].ID, api.TokenRequest{Label: "found again", Kind: api.DeviceToken})
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.Account(token.Secret, ""); err != nil {
		t.Fatal(err)
	} else if _, err := again.Me(bg); err != nil {
		t.Fatal("the server does not know a token made beside it:", err)
	}

	backup := filepath.Join(t.TempDir(), "backup")
	if _, err := side.Backup(bg, backup, false); err != nil {
		t.Fatal(err)
	}
	save(t, d, "after.txt", 0, &api.Content{Size: 1, Inline: []byte("x")})

	to := filepath.Join(t.TempDir(), "new")
	if _, err := Restore(bg, backup, s.dir, RestoreOptions{}); err == nil {
		t.Fatal("restored over a running server")
	}
	if _, err := Restore(bg, s.dir, to, RestoreOptions{}); err == nil {
		t.Fatal("restored from a running server")
	}
	if _, err := Restore(bg, t.TempDir(), to, RestoreOptions{}); err == nil {
		t.Fatal("restored from an empty folder")
	}
	epochs := map[string]bool{s.epoch: true}
	for _, dir := range []string{to, to + "2"} {
		if _, err := Restore(bg, backup, dir, RestoreOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := Restore(bg, backup, dir, RestoreOptions{}); err == nil {
			t.Fatal("restored over data")
		}
		if key, err := os.ReadFile(filepath.Join(dir, "tls.key")); err != nil || string(key) != "key" {
			t.Fatal("the certificate key was left out:", err)
		}
		r := open(t, dir)
		defer r.Close()
		if epochs[r.epoch] {
			t.Fatal("two copies of the data have the same epoch")
		}
		epochs[r.epoch] = true
		if got, err := r.Verify(bg, true); err != nil || len(got.Problems) > 0 {
			t.Fatalf("%+v %v", got, err)
		}
		b := &Account{s: r, token: a.token}
		info, _ := d.Info(bg)
		back, err := b.Open(bg, info.ID)
		if err != nil {
			t.Fatal(err)
		}
		reads(t, back, one.ID, 0, big)
		if _, err := back.Stat(bg, "after.txt"); api.CodeOf(err) != api.CodeNotFound {
			t.Fatal("more than the backup had:", err)
		}
	}
}

// A server that was killed leaves the end of its work in the log beside the database.
func TestRestoreFromAFolderWithALog(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	save(t, d, "a.txt", 0, &api.Content{Size: 1, Inline: []byte("x")})
	from := t.TempDir()
	if runtime.GOOS == "windows" {
		// Windows blocks reads of the lock file. This inline save needs only the database and log.
		for _, name := range []string{databaseFile, databaseFile + "-wal"} {
			if err := copyFile(filepath.Join(s.dir, name), filepath.Join(from, name)); err != nil {
				t.Fatal(err)
			}
		}
	} else if err := os.CopyFS(from, os.DirFS(s.dir)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(from, databaseFile+"-wal")); err != nil || info.Size() == 0 {
		t.Fatal("this copy has no log:", err)
	}
	to := filepath.Join(t.TempDir(), "new")
	if _, err := Restore(bg, from, to, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	r := open(t, to)
	defer r.Close()
	drives, err := (&Account{s: r, token: a.token}).Drives(bg)
	if err != nil || len(drives) != 1 || drives[0].Seq != 1+seqJump {
		t.Fatal(drives, err)
	}
}

func TestDeletedDrivesComeBackForAWhile(t *testing.T) {
	c := &clock{at: time.Now()}
	s, a, d := owned(t, t.TempDir(), c.now)
	defer s.Close()
	kept := save(t, d, "a.txt", 0, &api.Content{Size: 1, Inline: []byte("x")})
	info, _ := d.Info(bg)
	remove := func() {
		t.Helper()
		if err := a.DeleteDrive(bg, info.ID); err != nil {
			t.Fatal(err)
		}
	}
	remove()
	if _, err := d.Stat(bg, "a.txt"); err == nil {
		t.Fatal("a deleted drive can be read")
	}
	if gone, err := s.DriveUses(bg); err != nil || len(gone) != 1 || gone[0].ID != info.ID || gone[0].Deleted == nil {
		t.Fatal(gone, err)
	}
	c.add(purgeAfter - time.Hour)
	if _, err := s.Clean(bg); err != nil {
		t.Fatal(err)
	}
	if err := s.Undelete(bg, info.ID); err != nil {
		t.Fatal(err)
	}
	if e, err := d.Stat(bg, "a.txt"); err != nil || e.ID != kept.ID {
		t.Fatal(e, err)
	}
	if err := s.Undelete(bg, info.ID); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal(err)
	}
	remove()
	c.add(purgeAfter + time.Hour)
	if _, err := s.Clean(bg); err != nil {
		t.Fatal(err)
	}
	if err := s.Undelete(bg, info.ID); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal("still there after its time:", err)
	}
}

func TestUpgrade(t *testing.T) {
	now := migrations
	defer func() { migrations = now }()
	dir := t.TempDir()
	s, a, d := owned(t, dir, nil)
	big := noise(300 << 10)
	e := save(t, d, "big.bin", 0, send(t, d, big))
	info, _ := d.Info(bg)
	s.Close()

	migrations = append(slices.Clone(now), `CREATE TABLE extra (a TEXT); INSERT INTO nowhere VALUES (1)`)
	if _, err := Open(dir, Options{}); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("version %d", len(now)+1)) {
		t.Fatal("a broken upgrade went through:", err)
	}
	migrations = now
	open(t, dir).Close() // nothing of it is left

	migrations = append(slices.Clone(now), `CREATE TABLE extra (a TEXT); INSERT INTO extra SELECT id FROM drives`)
	if _, err := Attach(dir, Options{}); err == nil {
		t.Fatal("a command upgraded the data by itself")
	}
	up := open(t, dir)
	back, err := (&Account{s: up, token: a.token}).Open(bg, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	reads(t, back, e.ID, 0, big)
	if n := count(t, up, "extra"); n != 1 {
		t.Fatal(n)
	}
	up.Close()
	migrations = now
	if _, err := Open(dir, Options{}); err == nil || !strings.Contains(err.Error(), "newer Bonito") {
		t.Fatal("an older version opened newer data:", err)
	}
}

func TestDamagedBackup(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	good := save(t, d, "good.bin", 0, send(t, d, noise(100<<10)))
	content := send(t, d, noise(200<<10))
	bad := save(t, d, "bad.bin", 0, content)
	backup := filepath.Join(t.TempDir(), "backup")
	if _, err := s.Backup(bg, backup, false); err != nil {
		t.Fatal(err)
	}
	block := (&Disk{dir: filepath.Join(backup, "blocks")}).file(content.Blocks[0])
	whole, err := os.ReadFile(block)
	if err != nil {
		t.Fatal(err)
	}
	damage := func(data []byte) {
		t.Helper()
		if err := os.WriteFile(block, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Cut short, a block is copied again. Changed at the same size it takes a check.
	damage(whole[:10])
	if done, err := s.Backup(bg, backup, false); err != nil || done.Copied != 1 {
		t.Fatalf("%+v %v", done, err)
	}
	rotten := append([]byte("rot"), whole[3:]...)
	damage(rotten)
	if done, err := s.Backup(bg, backup, true); err != nil || done.Copied != 1 {
		t.Fatalf("%+v %v", done, err)
	}
	if now, err := os.ReadFile(block); err != nil || !slices.Equal(now, whole) {
		t.Fatal("the damage is still there:", err)
	}

	damage(rotten)
	to := filepath.Join(t.TempDir(), "new")
	if lost, err := Restore(bg, backup, to, RestoreOptions{}); err == nil || lost != 1 {
		t.Fatal("restored a damaged backup without a word:", lost, err)
	}
	if lost, err := Restore(bg, backup, to, RestoreOptions{Damaged: true}); err != nil || lost != 1 {
		t.Fatal(lost, err)
	}
	r := open(t, to)
	defer r.Close()
	info, _ := d.Info(bg)
	back, err := (&Account{s: r, token: a.token}).Open(bg, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := api.ReadFile(bg, back, good.ID, 0, 1<<20); err != nil {
		t.Fatal(err)
	}
	if _, _, err := api.ReadFile(bg, back, bad.ID, 0, 1<<20); err == nil {
		t.Fatal("a lost file can be read")
	}
	if got, err := r.Verify(bg, false); err != nil || len(got.Problems) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestBackupFolder(t *testing.T) {
	s, _, _ := owned(t, t.TempDir(), nil)
	defer s.Close()
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "thesis.doc"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{s.dir, filepath.Join(s.dir, "backup"), filepath.Dir(s.dir), other} {
		if _, err := s.Backup(bg, dir, false); err == nil {
			t.Errorf("backed up into %s", dir)
		}
	}
	if files, _ := os.ReadDir(other); len(files) != 1 {
		t.Fatal("left something behind:", files)
	}
}

func TestAttachLeavesUploadsAlone(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	s.log = slog.New(slog.NewTextHandler(t.Output(), nil)) // it failed once on Linux, and only the log has the reason
	stop := make(chan struct{})
	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(stop)
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			side, err := Attach(s.dir, Options{})
			if err != nil {
				t.Error(err)
				return
			}
			side.Close()
		}
	})
	for range 40 {
		send(t, d, noise(1<<20))
	}
}

func TestWritesWhileAnotherProgramHoldsTheDatabase(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	if err := s.write(bg, func(x *txn) error { return x.exec("PRAGMA busy_timeout = 20") }); err != nil {
		t.Fatal(err)
	}
	req := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "a.txt", Content: text("a")}}}
	if err := onDatabase(bg, databaseURL(filepath.Join(s.dir, databaseFile)), func(q *conn) error {
		if err := q.exec("BEGIN IMMEDIATE"); err != nil {
			return err
		}
		defer q.exec("ROLLBACK")
		if _, err := d.Commit(bg, req); api.CodeOf(err) != api.CodeUnavailable || !strings.Contains(err.Error(), "Try again") {
			t.Errorf("while it is locked: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Commit(bg, req); err != nil {
		t.Fatal(err)
	}
}

func TestUndeleteDuringAPurge(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, _ := d.Info(bg)
	if err := a.DeleteDrive(bg, info.ID); err != nil {
		t.Fatal(err)
	}
	// As a purge leaves it that was stopped after its first step.
	if err := s.write(bg, func(x *txn) error { return x.exec(`UPDATE drives SET deleted = ?`, purging) }); err != nil {
		t.Fatal(err)
	}
	if err := s.Undelete(bg, info.ID); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal("brought back a drive that is half gone:", err)
	}
	if all, err := s.DriveUses(bg); err != nil || len(all) != 0 {
		t.Fatal(all, err)
	}
	if _, err := s.Clean(bg); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "drives"); n != 0 {
		t.Fatal("the clean-up did not finish the purge")
	}
}

// A server with much to write gives up the lock only for a moment at a time.
func TestAttachWritesBesideABusyServer(t *testing.T) {
	s := fresh(t)
	side, err := Attach(s.dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer side.Close()
	q, err := s.connect(-1 << 10)
	if err != nil {
		t.Fatal(err)
	}
	gap := 2 * time.Millisecond
	if runtime.GOOS == "windows" {
		gap = 10 * time.Millisecond // its sleeps are coarse
	}
	stop, stopped := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			if err := q.exec("BEGIN IMMEDIATE"); err != nil {
				stopped <- err
				return
			}
			time.Sleep(60 * time.Millisecond)
			q.exec("ROLLBACK")
			select {
			case <-stop:
				stopped <- q.close()
				return
			default:
			}
			for free := time.Now(); time.Since(free) < gap; {
			}
		}
	}()
	var waited time.Duration
	for range 12 {
		time.Sleep(100 * time.Millisecond)
		start := time.Now()
		if err := side.SetSetting(bg, "other", "x"); err != nil {
			t.Error(err)
		}
		waited += time.Since(start)
	}
	close(stop)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if waited > 10*time.Second {
		t.Errorf("12 small writes waited %v", waited)
	}
}
