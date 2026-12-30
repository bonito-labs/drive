package vfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func (r *rig) disk(free uint64) {
	r.fs.room.mu.Lock()
	defer r.fs.room.mu.Unlock()
	r.fs.room.stat = func(context.Context) (fsys.Stat, error) { return fsys.Stat{Total: 100 << 30, Free: free}, nil }
	r.fs.room.left, r.fs.room.at = 0, time.Time{}
}

// cp does not look at what the system says when it closes a file. What it wrote
// while the disk was full must not go to the server with zeros for the rest.
func TestFullDiskSendsNothing(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	text := strings.Repeat("0123456789abcdef", 1<<16)
	a.do(a.save("old", text))
	a.flush()

	write := func(name string, off int64, p string) error {
		t.Helper()
		ino, err := a.walk(name)
		a.do(err)
		return a.fs.Write(bg, ino, []byte(p), off)
	}
	a.do(a.save("new", ""))
	a.disk(64<<20 + 100)
	a.do(write("new", 1000, "the end"))
	if err := write("new", 0, text[:1000]); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("wrote to a full disk: %v", err)
	}
	if err := write("old", 5, text); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("wrote to a full disk: %v", err)
	}
	a.do(write("old", 1, "x"))
	if err := a.save("more", "x"); err != nil {
		t.Fatalf("a small file: %v", err)
	}
	a.disk(1 << 20)
	if err := a.save("no", "x"); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("made a file on a full disk: %v", err)
	}

	check := func(when string) {
		t.Helper()
		if left := a.fs.Flush(bg); left != 2 {
			t.Errorf("%s: %d changes left", when, left)
		}
		if got := server(t, m); got["old"] != text || got["new"] != "" || got["more"] != "x" {
			t.Errorf("%s: the server has %d bytes of old, %q as new", when, len(got["old"]), got["new"])
		}
		s := a.fs.Status()
		if s.Refused != 2 || s.Problems[0] != (Problem{"new", tornWords}) || s.Problems[1].Path != "old" {
			t.Errorf("%s: status %+v", when, s)
		}
		if _, err := a.read("new"); !errors.Is(err, syscall.EIO) {
			t.Errorf("%s: read what is not there: %v", when, err)
		}
	}
	if !a.fs.Status().Full {
		t.Error("status does not say that the disk is full")
	}
	check("full")
	a.fs.Close()
	if cut, err := Cut(a.dir); err != nil || !slices.Equal(cut, []string{"new", "old"}) {
		t.Errorf("cut short: %v, %v", cut, err)
	}
	a.open()
	check("after a restart")
	if a.fs.Status().Full {
		t.Error("the disk has room again")
	}

	// The lost part comes after all, or the file is saved again.
	a.do(write("new", 0, text[:1000]))
	a.do(a.save("old", "saved again"))
	a.flush()
	equal(t, "server", server(t, m), map[string]string{"new": text[:1000] + "the end", "old": "saved again", "more": "x"})
}

// The save that met the full disk left the file empty, so the next one finds
// nothing to cut away.
func TestShorterSaveAfterFullDisk(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"short", ""} {
		m := apitest.NewMem("team")
		a := newRig(t, m, "ada")
		a.do(a.save("report", "the first report"))
		a.flush()
		a.disk(1 << 20)
		if err := a.save("report", "a much longer report"); !errors.Is(err, syscall.ENOSPC) {
			t.Fatalf("wrote to a full disk: %v", err)
		}
		a.disk(1 << 30)
		ino, err := a.walk("report")
		a.do(err)
		_, err = a.fs.Setattr(bg, ino, fsys.SetAttr{Size: new(int64)})
		a.do(err)
		if text != "" {
			a.do(a.fs.Write(bg, ino, []byte(text), 0))
		}
		if left := a.fs.Flush(bg); left != 0 {
			t.Errorf("%q was not sent: %+v", text, a.fs.Status())
		}
		equal(t, "server", server(t, m), map[string]string{"report": text})
	}
}

func TestDiskThatCannotBeWritten(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows shows no drive as a folder")
	}
	if os.Getuid() == 0 {
		t.Skip("root may write anywhere")
	}
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	files := filepath.Dir(a.fs.files.path("x"))
	if err := os.Chmod(files, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(files, 0o700)
	if err := a.save("two.txt", "two"); err == nil {
		t.Error("saved nowhere")
	}
	if left := a.fs.Flush(bg); left != 1 || len(server(t, m)) > 0 {
		t.Errorf("%d left, server has %q", left, server(t, m))
	}
}

// The disk is so full that not even the journal can say that a file is cut.
func TestCutShortWithoutJournal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows shows no drive as a folder")
	}
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save("old", "the old text"))
	a.flush()
	ino, err := a.walk("old")
	a.do(err)
	a.do(a.fs.Write(bg, ino, []byte("THE"), 0))
	a.fs.journal.abandon()
	a.disk(1 << 20)
	if err := a.fs.Write(bg, ino, []byte("text"), 100); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("wrote to a full disk: %v", err)
	}
	a.crash()
	a.open()
	if left := a.fs.Flush(bg); left != 1 || server(t, m)["old"] != "the old text" {
		t.Errorf("%d left, server has %q", left, server(t, m))
	}
	a.do(a.save("old", "saved again"))
	a.crash()
	a.open()
	a.flush()
	equal(t, "server", server(t, m), map[string]string{"old": "saved again"})
}
