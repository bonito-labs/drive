package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/remote"
)

type appSession struct {
	t     *testing.T
	in    *io.PipeWriter
	lines chan appReply
	ended chan int
}

func startApp(t *testing.T, c computer) *appSession {
	in, tell := io.Pipe()
	hear, out := io.Pipe()
	s := &appSession{t: t, in: tell, lines: make(chan appReply, 1000), ended: make(chan int, 1)}
	go func() {
		env := Env{Stdin: in, Stdout: out, Stderr: io.Discard, Getenv: func(k string) string { return c[k] }}
		s.ended <- run(context.Background(), env, []string{"app"})
		out.Close()
	}()
	go func() {
		defer close(s.lines)
		for dec := json.NewDecoder(hear); ; {
			var r appReply
			if dec.Decode(&r) != nil {
				return
			}
			s.lines <- r
		}
	}()
	t.Cleanup(func() { tell.Close() })
	return s
}

func (s *appSession) send(r appRequest) {
	s.t.Helper()
	if err := json.NewEncoder(s.in).Encode(r); err != nil {
		s.t.Fatal(err)
	}
}

func (s *appSession) until(what string, ok func(appReply) bool) appReply {
	s.t.Helper()
	timeout := time.After(30 * time.Second)
	for {
		select {
		case r, open := <-s.lines:
			if !open {
				s.t.Fatalf("it ended before it said %s", what)
			}
			if ok(r) {
				return r
			}
		case <-timeout:
			s.t.Fatalf("it never said %s", what)
		}
	}
}

func TestAppHelper(t *testing.T) {
	c := newComputer(t)
	s := startApp(t, c)
	first := s.until("that nothing is set up", func(r appReply) bool { return r.Status != nil })
	if first.Status.Running != nil || len(first.Status.Servers) != 0 {
		t.Errorf("%+v", first.Status)
	}
	c.ok(t, "up", "--drive", "Notes")
	s.send(appRequest{Refresh: true})
	up := s.until("that the drive is there", func(r appReply) bool {
		return r.Status != nil && r.Status.Running != nil && len(r.Status.Servers) == 1 && len(r.Status.Servers[0].Drives) == 1
	}).Status
	if got := up.Servers[0]; !got.Local || got.Error != "" || got.Drives[0].Name != "Notes" || !got.Drives[0].Write || up.Default != "local/Notes" {
		t.Errorf("%+v", up)
	}

	dir := t.TempDir()
	for name, text := range map[string]string{"plan.md": "new", "photos/a.txt": "a", "photos/in/b.txt": "b", "photos/.git/x": "no"} {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if r := bonito(c, "old", "put", "-", "plan.md"); r.status != 0 {
		t.Fatalf("%+v", r)
	}
	s.send(appRequest{ID: 7, Drive: "local/Notes", Add: []string{filepath.Join(dir, "plan.md"), filepath.Join(dir, "photos")}})
	r := s.until("that files were added", func(r appReply) bool { return r.ID == 7 && (r.Added != nil || r.Error != "") })
	if r.Added == nil || r.Added.Files != 3 || r.Added.Skipped != 1 || r.Added.Path != "plan 2.md" {
		t.Fatalf("%+v %+v", r, r.Added)
	}
	for name, want := range map[string]string{"plan.md": "old", "plan 2.md": "new", "photos/in/b.txt": "b"} {
		if got := c.ok(t, "cat", name); got.out != want {
			t.Errorf("%s is %q, want %q", name, got.out, want)
		}
	}
	s.send(appRequest{ID: 8, Drive: "local/Notes", Add: []string{filepath.Join(dir, "missing")}})
	if r := s.until("what is wrong", func(r appReply) bool { return r.ID == 8 && r.Added != nil }); r.Added.Files != 0 || r.Added.Failed != 1 || r.Added.Why != "missing: It is not there any more." {
		t.Errorf("%+v", r.Added)
	}

	folder := filepath.Join(dir, "project")
	metadata, bad := "Icon\r", "two\nlines.txt"
	if runtime.GOOS == "windows" {
		// Windows allows the NEXT LINE control character in a file name.
		metadata, bad = "desktop.ini", "two\u0085lines.txt"
	}
	for _, name := range []string{"notes.txt", metadata, bad, "secret.txt", "closed/in.txt"} {
		file := filepath.Join(folder, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"secret.txt", "closed"} {
		file := filepath.Join(folder, name)
		if runtime.GOOS == "windows" {
			// Chmod only sets the read-only bit. Deny everyone read or list access.
			if out, err := exec.Command("icacls", file, "/deny", "*S-1-1-0:(RD)").CombinedOutput(); err != nil {
				t.Fatalf("deny read: %v: %s", err, out)
			}
			t.Cleanup(func() {
				if out, err := exec.Command("icacls", file, "/remove:d", "*S-1-1-0").CombinedOutput(); err != nil {
					t.Errorf("restore read: %v: %s", err, out)
				}
			})
		} else if err := os.Chmod(file, 0); err != nil {
			t.Fatal(err)
		} else if name == "closed" {
			t.Cleanup(func() { os.Chmod(file, 0o700) })
		}
	}
	s.send(appRequest{ID: 9, Drive: "local/Notes", Add: []string{folder}})
	r = s.until("what could not be added", func(r appReply) bool { return r.ID == 9 && (r.Added != nil || r.Error != "") })
	files, failed, why := 1, 3, "closed: You may not read it."
	if os.Geteuid() == 0 { // reads them all
		files, failed, why = 3, 1, "twolines.txt: File names cannot contain control characters."
	}
	if r.Added == nil || r.Added.Files != files || r.Added.Skipped != 1 || r.Added.Failed != failed || r.Added.Why != why {
		t.Errorf("%+v %+v", r, r.Added)
	}
	if got := c.ok(t, "cat", "project/notes.txt"); got.out != "notes.txt" {
		t.Errorf("%q", got.out)
	}

	c.ok(t, "down")
	gone := s.until("that the server stopped", func(r appReply) bool {
		return r.Status != nil && r.Status.Running == nil && r.Status.Servers[0].Code != ""
	})
	if gone.Status.Servers[0].Code != api.CodeUnavailable {
		t.Errorf("%+v", gone.Status.Servers[0])
	}
	s.in.Close()
	select {
	case status := <-s.ended:
		if status != 0 {
			t.Errorf("status %d", status)
		}
	case <-time.After(10 * time.Second):
		t.Error("it runs on without the app")
	}
}

func TestAppHearsOfTheSharedStorage(t *testing.T) {
	f, a := newCloud(t), newComputer(t)
	a.up(t)
	mustConnect(t, f, a, project)
	f.fail(func(string, string) error { return remote.ErrUnavailable })
	if r := bonito(a, "x", "put", "-", "Drive:x.txt"); r.status == 0 {
		t.Fatal("saved without storage")
	}
	app := startApp(t, a)
	app.until("that the storage is away", func(r appReply) bool {
		return r.Status != nil && r.Status.Running != nil && strings.Contains(r.Status.Running.Notice, "does not answer")
	})
	f.fail(nil)
	app.until("that it is back", func(r appReply) bool {
		return r.Status != nil && r.Status.Running != nil && r.Status.Running.Notice == ""
	})
}
