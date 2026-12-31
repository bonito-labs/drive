//go:build darwin || linux

package cli

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/mount"
)

// A mount through the real commands, with a server that goes away and a process
// that dies. BONITO_TEST_MOUNT=1 turns it on.
func TestMountCommands(t *testing.T) {
	if os.Getenv("BONITO_TEST_MOUNT") == "" {
		t.Skip("BONITO_TEST_MOUNT is not set")
	}
	c := newComputer(t)
	t.Setenv("BONITO_NOBROWSE", "1")
	dir := filepath.Join(os.Getenv("HOME"), "mnt")
	t.Cleanup(func() { // before the server stops
		c.run("unmount", "--all", "--force")
		if on, err := mount.Mounted(dir); on || err != nil {
			t.Errorf("still mounted: %v", mount.Detach(context.Background(), dir, true))
		}
	})
	watchdog := time.AfterFunc(2*time.Minute, func() { mount.Detach(context.Background(), dir, true) })
	defer watchdog.Stop()

	record := func() mountRecord { return mountRecords(c["BONITO_HOME"])[0] }
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	remote := func(name, want string) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			r := c.run("cat", "--drive", "Drive", name)
			if r.out == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s is %+v, want %q", name, r, want)
			}
		}
	}

	c.ok(t, "up")
	c.ok(t, "mount", "Drive", dir)
	if r := c.ok(t, "mount", "Drive", dir); !strings.Contains(r.out, "is already in") {
		t.Errorf("%+v", r)
	}
	write("a", "one")
	remote("a", "one")

	c.ok(t, "down")
	write("a", "two")
	if r := c.ok(t, "status"); !strings.Contains(r.out, "Not sent yet: 1 change (a)") {
		t.Errorf("%s", r.out)
	}
	if r := c.ok(t, "unmount", dir); !strings.Contains(r.out, "Not sent yet: 1 change (a)") {
		t.Errorf("%s", r.out)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the folder is still there, and someone could save into it")
	}
	if r := c.ok(t, "status"); !strings.Contains(r.out, "To send it, run bonito mount Drive.") {
		t.Errorf("%s", r.out)
	}
	c.ok(t, "mount") // without the server
	if data, err := os.ReadFile(filepath.Join(dir, "a")); string(data) != "two" {
		t.Errorf("%q %v", data, err)
	}
	c.ok(t, "up")
	remote("a", "two")

	write("b", "three")
	pid := record().PID
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for processAlive(pid) {
		time.Sleep(10 * time.Millisecond)
	}
	if r := c.ok(t, "status"); !strings.Contains(r.out, "stopped without unmounting") {
		t.Errorf("%s", r.out)
	}
	// macOS does this by itself after a while.
	if err := mount.Detach(context.Background(), dir, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lost"), nil, 0o600); err == nil && os.Getuid() != 0 {
		t.Error("a program could save into the folder without the drive")
	}
	os.Remove(filepath.Join(dir, "lost"))
	c.ok(t, "mount")
	remote("b", "three")
	pid = record().PID
	stopProcess(pid) // as when the computer shuts down
	for deadline := time.Now().Add(20 * time.Second); processAlive(pid); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("SIGTERM did not end the mount")
		}
	}
	if on, err := mount.Mounted(dir); on || err != nil {
		t.Errorf("mounted %v after SIGTERM: %v", on, err)
	}
	if r := c.ok(t, "unmount"); !strings.Contains(r.out, "No drive is mounted") {
		t.Errorf("%+v", r)
	}
}

func TestMountFolders(t *testing.T) {
	if os.Getenv("BONITO_TEST_MOUNT") == "" {
		t.Skip("BONITO_TEST_MOUNT is not set")
	}
	c := newComputer(t)
	t.Setenv("BONITO_NOBROWSE", "1")
	home, err := filepath.EvalSymlinks(os.Getenv("HOME"))
	if err != nil {
		t.Fatal(err)
	}
	at := func(name string) string { return filepath.Join(home, name) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	places := []string{at("par/m"), at("par2/m"), at("real")}
	force := func() {
		for _, dir := range places {
			if on, _ := mount.Mounted(dir); on {
				t.Errorf("%s was still mounted: %v", dir, mount.Detach(context.Background(), dir, true))
			}
		}
	}
	t.Cleanup(func() {
		c.run("unmount", "--all", "--force")
		force()
	})
	watchdog := time.AfterFunc(2*time.Minute, force)
	defer watchdog.Stop()
	c.ok(t, "up")

	must(os.Mkdir(at("par"), 0o700))
	c.ok(t, "mount", "Drive", at("par/m"))

	other := computer{}
	maps.Copy(other, c)
	other["BONITO_HOME"] = at("other")
	must(os.Mkdir(at("other"), 0o700))
	saved, err := os.ReadFile(filepath.Join(c["BONITO_HOME"], "config.json"))
	must(err)
	must(os.WriteFile(filepath.Join(at("other"), "config.json"), saved, 0o600))
	if r := other.run("mount", "Drive", at("par/m")); r.status == 0 || !strings.Contains(r.errOut, "already mounted") {
		t.Errorf("mounted over a mount of someone else: %+v", r)
	}

	must(os.Rename(at("par"), at("par2")))
	time.Sleep(3 * time.Second) // the mount looks where it is
	must(os.WriteFile(at("par2/m/a"), []byte("one"), 0o600))
	if r := c.ok(t, "status"); !strings.Contains(r.out, at("par2/m")) {
		t.Errorf("%s", r.out)
	}
	c.ok(t, "unmount", at("par2/m"))

	must(os.Mkdir(at("real"), 0o700))
	must(os.Symlink("real", at("link")))
	var all sync.WaitGroup
	for range 3 { // at once
		all.Go(func() {
			if r := c.run("mount", "Drive", at("link")); r.status != 0 {
				t.Errorf("%+v", r)
			}
		})
	}
	all.Wait()
	if data, err := os.ReadFile(at("link/a")); string(data) != "one" {
		t.Errorf("%q %v", data, err)
	}
	c.ok(t, "unmount", at("link"))
	if list, err := os.ReadDir(at("real")); len(list) != 0 || err != nil {
		t.Errorf("%v %v", list, err)
	}
}

// An agent gets a folder of its own, next to that of the person.
func TestMountAsAgent(t *testing.T) {
	if os.Getenv("BONITO_TEST_MOUNT") == "" {
		t.Skip("BONITO_TEST_MOUNT is not set")
	}
	c := newComputer(t)
	t.Setenv("BONITO_NOBROWSE", "1")
	home, err := filepath.EvalSymlinks(os.Getenv("HOME")) // as the mount shows it
	if err != nil {
		t.Fatal(err)
	}
	mine, its := filepath.Join(home, "mine"), filepath.Join(home, "its")
	force := func() {
		for _, dir := range []string{mine, its} {
			if on, _ := mount.Mounted(dir); on {
				t.Errorf("%s was still mounted: %v", dir, mount.Detach(context.Background(), dir, true))
			}
		}
	}
	t.Cleanup(func() {
		c.run("unmount", "--all", "--force")
		force()
	})
	watchdog := time.AfterFunc(2*time.Minute, force)
	defer watchdog.Stop()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	says := func(want string, args ...string) {
		t.Helper()
		var r result
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if r = c.run(args...); strings.Contains(r.out+r.errOut, want) {
				return
			}
		}
		t.Fatalf("bonito %s does not say %q: %+v", strings.Join(args, " "), want, r)
	}
	names := func(dir string) string {
		t.Helper()
		list, err := os.ReadDir(dir)
		must(err)
		var out []string
		for _, e := range list {
			out = append(out, e.Name())
		}
		return strings.Join(out, " ")
	}

	must(os.Mkdir(filepath.Join(home, ".claude"), 0o700))
	c.ok(t, "up")
	c.ok(t, "mount", "Drive", mine)
	must(os.MkdirAll(filepath.Join(mine, "docs"), 0o700))
	must(os.WriteFile(filepath.Join(mine, "docs", "a"), []byte("one"), 0o600))
	must(os.WriteFile(filepath.Join(mine, "secret"), []byte("mine"), 0o600))
	says("one", "cat", "docs/a")
	says("mine", "cat", "secret")

	says("claude is not connected. Run bonito connect claude first.", "mount", "--as", "claude")
	c.ok(t, "connect", "claude", "--yes", "--folder", "docs")
	says(its+" as claude", "mount", "--as", "claude", its)
	if got := names(its); got != "a" {
		t.Errorf("the agent sees %s", got)
	}
	must(os.WriteFile(filepath.Join(its, "b"), []byte("by an agent"), 0o600))
	says("by an agent", "cat", "docs/b")
	says("shows Drive as claude", "status")
	if r := c.ok(t, "history", "--json", "docs/b"); !strings.Contains(r.out, `"kind":"agent"`) || !strings.Contains(r.out, `"session":"folder-`) {
		t.Errorf("%s", r.out)
	} else {
		_, rest, _ := strings.Cut(r.out, `"session":"`)
		id, _, _ := strings.Cut(rest, `"`)
		c.ok(t, "undo", "--session", id, "--yes")
		says("There is nothing there", "cat", "docs/b")
	}
	says("one", "cat", "docs/a")
	c.ok(t, "rules", "add", "read-only", "docs/")
	must(os.WriteFile(filepath.Join(mine, "docs", "c"), []byte("a person may"), 0o600))
	says("a person may", "cat", "docs/c")
	os.WriteFile(filepath.Join(its, "d"), []byte("an agent may not"), 0o600)
	says("Cannot save docs/d:", "status")
	if r := c.run("cat", "docs/d"); r.status == 0 {
		t.Errorf("a rule for agents does not hold in the folder: %+v", r)
	}
	c.ok(t, "unmount", its)
	if got := names(mine); !strings.Contains(got, "secret") {
		t.Errorf("the person sees %s", got)
	}

	c.ok(t, "connect", "claude", "--yes", "--read-only")
	says("claude can read there, not change files.", "mount", "--as", "claude")
	if err := os.WriteFile(filepath.Join(its, "a"), []byte("x"), 0o600); err == nil {
		t.Error("a read-only agent could write")
	}
	c["CLAUDECODE"] = "1"
	says("can mount only as itself", "mount", "--as", "codex")
	says("is already in "+its+" as claude", "mount")
	c["CLAUDECODE"] = ""
	c.ok(t, "disconnect", "claude", "--yes")
	says("Run bonito connect claude first", "status")
}
