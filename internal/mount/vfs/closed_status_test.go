package vfs

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestClosedStatusKeepsFolderScope(t *testing.T) {
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.mkdir("in"))
	a.do(a.save("in/old", "A"))
	a.flush()
	d := m.Open(apitest.Grant{Actor: actor("scoped"), Prefix: "in"})
	r := &rig{t: t, name: "scoped", dir: t.TempDir(), drive: &flaky{Drive: d}}
	r.open()
	r.drive.partition(true)
	r.do(r.save("new", "B"))
	r.do(r.remove("old"))
	live := r.fs.Status().UnsentPaths
	r.do(r.fs.Close())
	r.fs = nil
	got, err := InspectWaiting(r.dir)
	r.do(err)
	if !slices.Equal(live, []string{"in/new", "in/old"}) || !slices.Equal(got.Unsent, live) {
		t.Fatalf("paths when mounted %q, when closed %q", live, got.Unsent)
	}
}

// Include directory times to catch even sidecars created and then removed.
func journalSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// On Windows the parent listing can still have an old directory
		// time. Query the path itself before WalkDir opens the directory.
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		var b []byte
		if !e.IsDir() {
			if b, err = os.ReadFile(path); err != nil {
				return err
			}
		}
		out[path] = fmt.Sprintf("%d %x", info.ModTime().UnixNano(), sha256.Sum256(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestClosedFolderStatus(t *testing.T) {
	s, want := newFolderRig(t, "box")
	id := s.one("box")
	if _, err := InspectWaiting(s.dir); !errors.Is(err, ErrBusy) {
		t.Fatalf("while mounted: %v", err)
	}
	s.do(s.fs.Close())
	s.fs = nil
	paths := []string{"box", "box/a.txt", "box/sub", "box/sub/b.txt"}
	check := func(reason string) {
		t.Helper()
		before := journalSnapshot(t, s.dir)
		got, err := InspectWaiting(s.dir)
		s.do(err)
		if !slices.Equal(got.Unsent, paths) || len(got.Problems) != len(paths) {
			t.Fatalf("closed: %+v", got)
		}
		if reason == "refused" && !strings.Contains(got.Problems[0].Message, "rename the folder or save a new file in it") {
			t.Fatalf("missing folder advice: %+v", got.Problems[0])
		}
		for i, p := range got.Problems {
			if p.Path != paths[i] || p.Reason != reason || strings.Contains(p.Message, id) {
				t.Fatalf("problem %d: %+v, want %s for %s", i, p, reason, paths[i])
			}
			reason = "blocked_by_folder"
		}
		equal(t, "unchanged journal and data", journalSnapshot(t, s.dir), before)
	}
	check("approval_requested")
	s.refuse(id)
	check("approval_requested") // still unknown here
	s.rig.drive.partition(true)
	s.open()
	st := s.fs.Status()
	if len(st.Problems) != 1 || !strings.Contains(st.Problems[0].Message, lastApproval) || strings.Contains(st.Problems[0].Message, id) {
		t.Fatalf("offline: %+v", st)
	}
	equal(t, "offline paths and bytes", s.tree(), want)
	s.do(s.fs.Close())
	s.fs = nil
	s.rig.drive.partition(false)
	s.open()
	s.waitFor("refused folder", func() bool {
		st := s.fs.Status()
		return len(st.Problems) == 1 && st.Problems[0] == (Problem{"box", saidNoWords})
	})
	s.do(s.fs.Close())
	s.fs = nil
	sent := s.requests()
	check("refused")
	s.open()
	s.waitFor("reconnected", s.fs.current.Load)
	s.quiet()
	st = s.fs.Status()
	if st.Unsent != 4 || st.Refused != 1 || st.Blocked != 3 || !slices.Equal(st.BlockedPaths, paths[1:]) || s.requests() != sent {
		t.Fatalf("reopened: %+v, saves %d, want %d", st, s.requests(), sent)
	}
	equal(t, "reopened paths and bytes", s.tree(), want)
	equal(t, "drive", s.drive(), nil)
}

// A prior journal has no manifests table, save receipts or session fields.
// Its last changes may still be in the WAL after a crash.
func TestInspectLegacyJournal(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, journalFile))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`
		PRAGMA journal_mode=wal;
		CREATE TABLE nodes (ino INTEGER PRIMARY KEY, node BLOB NOT NULL);
		CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO nodes VALUES (1,'{"i":1,"id":"root","d":true}');
		PRAGMA wal_checkpoint(truncate);
		INSERT INTO nodes VALUES
			(2,'{"i":2,"p":1,"n":"a","x":true}'),
			(3,'{"i":3,"p":1,"n":"b","x":true,"ho":"refused"}'),
			(4,'{"i":4,"p":1,"n":"c","x":true,"ho":"hold_old"}'),
			(5,'{"i":5,"p":1,"n":"d","x":true,"ho":"deleted-after-save"}'),
			(6,'{"i":6,"p":1,"n":"e","x":true,"to":[[0,10]]}'),
			(7,'{"i":7,"g":true,"rn":"gone","ho":"held_delete"}');`)
	if err != nil {
		t.Fatal(err)
	}
	for _, wal := range []bool{true, false} {
		if !wal {
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
		}
		before := journalSnapshot(t, dir)
		got, err := InspectWaiting(dir)
		if err != nil || !slices.Equal(got.Unsent, []string{"a", "b", "c", "d", "e"}) || len(got.Problems) != 4 {
			t.Fatalf("wal=%v: %+v, %v", wal, got, err)
		}
		for i, reason := range []string{"refused", "approval_requested", "deleted_after_save", "incomplete"} {
			p := got.Problems[i]
			if p.Path != got.Unsent[i+1] || p.Reason != reason || p.Message == "" {
				t.Fatalf("wal=%v: problem %+v, want %s", wal, p, reason)
			}
		}
		if waiting, err := Waiting(dir); err != nil || !slices.Equal(waiting, got.Unsent) {
			t.Fatalf("Waiting: %q, %v", waiting, err)
		}
		if cut, err := Cut(dir); err != nil || !slices.Equal(cut, []string{"e"}) {
			t.Fatalf("Cut: %q, %v", cut, err)
		}
		equal(t, "unchanged legacy journal", journalSnapshot(t, dir), before)
	}
}
