package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount"
)

// What up and join use outside tests.
var shipped = mountDrive

// No test shows a folder on this computer unless it asks for that.
func init() { mountDrive = nil }

func showFolders(t *testing.T) {
	mountDrive = shipped
	t.Cleanup(func() { mountDrive = nil })
}

func TestUpAndJoinWithoutAFolder(t *testing.T) {
	if shipped == nil {
		t.Fatal("up and join show no folder")
	}
	showFolders(t)
	taken := func(c computer) {
		dir := filepath.Join(c["HOME"], "Bonito", "Drive")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "mine"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	says := func(r result) {
		t.Helper()
		var lines []string
		for line := range strings.Lines(r.out) {
			if strings.HasPrefix(line, "No folder: ") {
				lines = append(lines, line)
			}
		}
		why, mounts := "is not empty", true
		if !canMount {
			why, mounts = "cannot show a drive as a folder", false
		}
		if len(lines) != 1 || !strings.Contains(lines[0], why) || strings.Contains(r.out, "To try again: bonito mount") != mounts || strings.Contains(r.out, "see them as a folder") != mounts {
			t.Errorf("why there is no folder: %+v", r)
		}
	}
	a := newComputer(t)
	taken(a)
	says(a.ok(t, "up"))
	if made := a.up(t); made.Folder != "" || made.NoFolder == "" {
		t.Errorf("%+v", made)
	}
	mine := linkIn(t, a.ok(t, "invite", "--me", "--yes").out)
	b := newComputer(t)
	taken(b)
	says(b.ok(t, "join", mine))
}

// Real mounts, with BONITO_TEST_MOUNT=1.
func TestUpAndJoinShowAFolder(t *testing.T) {
	if os.Getenv("BONITO_TEST_MOUNT") == "" {
		t.Skip("BONITO_TEST_MOUNT is not set")
	}
	showFolders(t)
	t.Setenv("BONITO_NOBROWSE", "1")
	// The cleanup of a computer is registered after those of newComputer, so it
	// runs first: nothing may stop or be removed under a mount.
	computerHere := func() computer {
		c := newComputer(t)
		// On a disk that ignores case, ~/Bonito would be the BONITO_HOME here.
		c["HOME"] = filepath.Join(c["HOME"], "me")
		dir := filepath.Join(c["HOME"], "Bonito", "Drive")
		t.Cleanup(func() {
			c.run("unmount", "--all", "--force")
			if on, _ := mount.Mounted(dir); on {
				t.Errorf("%s was still mounted", dir)
				mount.Detach(context.Background(), dir, true)
			}
		})
		return c
	}
	shows := func(c computer, out string) string {
		t.Helper()
		dir := filepath.Join(c["HOME"], "Bonito", "Drive")
		if on, err := mount.Mounted(dir); !on || err != nil || !strings.Contains(out, "Folder: ") || strings.Contains(out, "bonito mount") {
			t.Fatalf("no folder at %s: %v %v\n%s", dir, on, err, out)
		}
		return dir
	}
	a := computerHere()
	dir := shows(a, a.ok(t, "up").out)
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	shows(a, a.ok(t, "up").out)
	mine := linkIn(t, a.ok(t, "invite", "--me", "--yes").out)
	other := linkIn(t, a.ok(t, "invite").out)
	for _, link := range []string{mine, other} {
		c := computerHere()
		shows(c, c.ok(t, "join", link).out)
	}
}

func TestSelf(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "a folder", "bonito")
	if err := os.MkdirAll(filepath.Dir(exe), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	old := executable
	executable = func() (string, error) { return exe, nil }
	t.Cleanup(func() { executable = old })
	at := func(path string) Env { return Env{Getenv: func(string) string { return path }} }
	want := "'" + exe + "'"
	if runtime.GOOS == "windows" {
		want = "& " + want
	}
	if got := self(at(dir)); got != want {
		t.Errorf("not on the PATH: %s", got)
	}
	if got := self(at(dir + string(os.PathListSeparator) + filepath.Dir(exe))); got != "bonito" {
		t.Errorf("on the PATH: %s", got)
	}
	c := newComputer(t)
	if r := c.ok(t, "up"); !strings.Contains(r.out, want+" open") {
		t.Errorf("up: %s", r.out)
	}
}

func TestJoinAsksNothing(t *testing.T) {
	person(t)
	a := newComputer(t)
	a.up(t)
	a.ok(t, "share", "on")
	join := func(c computer, args ...string) result {
		t.Helper()
		link := linkIn(t, a.ok(t, "invite").out)
		r := c.ok(t, append([]string{"join", link}, args...)...)
		if strings.Contains(r.errOut, "Your name [") {
			t.Errorf("join asks: %s", r.errOut)
		}
		return r
	}
	// Both are this user of this Mac, as the owner is.
	owner := a.me(t).User.Name
	b := newComputer(t)
	r := join(b)
	name := b.me(t).User.Name
	if name != owner+" 2" || !strings.Contains(r.errOut, "You join as "+name) || !strings.Contains(r.errOut, "bonito person remove") {
		t.Fatalf("joined as %q beside %q: %s", name, owner, r.errOut)
	}
	// A name that was chosen is not changed, and the link still works after it was refused.
	c := newComputer(t)
	link := linkIn(t, a.ok(t, "invite").out)
	if r := c.run("join", "--name", name, link); r.status != ExitConflict || !strings.Contains(r.errOut, "--name NAME") {
		t.Fatalf("a taken name: %+v", r)
	}
	// The Mac app shows the text and goes by the code.
	var failed struct{ Error api.Error }
	if r := c.run("join", "--json", "--name", name, link); r.status != ExitConflict || json.Unmarshal([]byte(r.out), &failed) != nil ||
		failed.Error.Code != api.CodeExists || failed.Error.Message == "" || strings.Contains(r.out, "--name") {
		t.Fatalf("a taken name with --json: %+v", r)
	}
	c.ok(t, "join", "--name", "Cy", link)

	// The way to another name that join names works.
	a.ok(t, "person", "remove", "--yes", name)
	join(b, "--name", "Bea")
	if got := b.me(t).User.Name; got != "Bea" {
		t.Errorf("renamed to %q", got)
	}
}

func TestServiceHint(t *testing.T) {
	c := newComputer(t)
	r := c.run("open")
	if r.status == 0 {
		t.Fatalf("%+v", r)
	}
	_, _, err := openAccount(t.Context(), Env{Getenv: func(k string) string { return c[k] }}, "")
	if got := serviceHint(err, true); !strings.Contains(got.Error(), "invite --me") {
		t.Errorf("root: %v", got)
	}
	if got := serviceHint(err, false); got != err {
		t.Errorf("others: %v", got)
	}
}
