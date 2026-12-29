package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount/points"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

func init() {
	if len(os.Args) > 1 && os.Args[1] == mountProcess {
		if os.Getenv(pretendMounts) != "" {
			os.Exit(pretendProcess())
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		os.Exit(Main(ctx, os.Args[1:]))
	}
}

func TestPlanMount(t *testing.T) {
	c := newComputer(t)
	c.ok(t, "up")
	home := os.Getenv("HOME")
	env := Env{Getenv: func(k string) string {
		if k == "HOME" {
			return home
		}
		return c[k]
	}}
	plan := func(name, folder string) mountRecord {
		t.Helper()
		r, err := planMount(t.Context(), env, name, folder)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := plan("", "")
	if r.Folder != filepath.Join(home, "Bonito", "Drive") || r.Drive != "Drive" || r.Server != "local" {
		t.Errorf("%+v", r)
	}
	if other := plan("local/Drive", "~/elsewhere"); other.Folder != filepath.Join(home, "elsewhere") || other.state != r.state {
		t.Errorf("%+v", other)
	}
	if _, err := planMount(t.Context(), env, "nothing", ""); err == nil || !strings.Contains(err.Error(), "There is no drive") {
		t.Errorf("%v", err)
	}

	// What was mounted here before works without the server.
	c.ok(t, "down")
	if _, err := planMount(t.Context(), env, "", ""); api.CodeOf(err) != api.CodeUnavailable {
		t.Errorf("%v", err)
	}
	r.Folder = filepath.Join(home, "chosen")
	if err := os.MkdirAll(r.state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	if again := plan("Drive", ""); !reflect.DeepEqual(again, r) {
		t.Errorf("%+v, want %+v", again, r)
	}
}

// These folders are refused before anything is asked or made.
func TestMountRefusesFolders(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows shows no drive as a folder")
	}
	c := newComputer(t)
	for folder, want := range map[string]string{
		"/": "belongs to the system", "/usr": "belongs to the system", "~": "is your home folder",
		os.Getenv("HOME"): "is your home folder", filepath.Dir(os.Getenv("HOME")): "holds your home folder",
	} {
		if r := c.run("mount", "Drive", folder); r.status == 0 || !strings.Contains(r.errOut, want) || r.out != "" {
			t.Errorf("%s: %+v, want %q", folder, r, want)
		}
	}
	if _, err := os.Stat(filepath.Join(c["BONITO_HOME"], mountsFolder)); err == nil {
		t.Error("a refused mount left a private folder")
	}
}

// A mount died, and a disk is in its folder now. Trying to unmount that would
// fail here, since the folder does not exist.
func TestUnmountLeavesOthersAlone(t *testing.T) {
	c := newComputer(t)
	c.ok(t, "up")
	dir := filepath.Join(t.TempDir(), "gone", "Drive")
	state := filepath.Join(c["BONITO_HOME"], mountsFolder, "drv_x")
	left := func() {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(state, "files"), 0o700); err != nil {
			t.Fatal(err)
		}
		below := fmt.Sprintf(`{"id": "old", "dir": %q, "mode": 448}`, dir)
		if err := os.WriteFile(filepath.Join(state, "files", "mounted"), []byte(below), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := (mountRecord{Drive: "Old", DriveID: "drv_x", Folder: dir, Address: "127.0.0.1:1", state: state}).save(); err != nil {
			t.Fatal(err)
		}
	}
	defer func(old func() ([]points.Point, error)) { points.List = old }(points.List)
	points.List = func() ([]points.Point, error) {
		return []points.Point{{ID: "disk", Dir: "/"}, {ID: "old", Dir: dir}, {ID: "another", Dir: dir, Ours: true}}, nil
	}
	for _, args := range [][]string{{"unmount", dir}, {"unmount", "--all"}, {"unmount", "--force", "--all"}, {"down"}} {
		left()
		if r := c.run(args...); r.status != 0 || strings.Contains(r.out+r.errOut, "umount") {
			t.Errorf("%q: %+v", args, r)
		}
	}
}

func TestLooksLikeFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows shows no drive as a folder")
	}
	for arg, want := range map[string]bool{"Drive": false, "local/Drive": false, "~/x": true, "/mnt/x": true, "./x": true, "..": true, "~": true} {
		if looksLikeFolder(filepath.FromSlash(arg)) != want {
			t.Errorf("%s: %v", arg, !want)
		}
	}
}

func TestMountControl(t *testing.T) {
	calls := 0
	s := httptest.NewServer(control("key", func() mountState { return mountState{Folder: "/here"} }, func(r stopRequest) stopReply {
		if calls++; !r.Force {
			return stopReply{Error: "busy"}
		}
		return stopReply{Left: 2}
	}))
	defer s.Close()
	r := mountRecord{Address: strings.TrimPrefix(s.URL, "http://"), Key: "key"}
	if live, ok := r.live(t.Context()); !ok || live.Folder != "/here" {
		t.Errorf("%+v %v", live, ok)
	}
	if _, err := stopMount(t.Context(), r, false); err == nil || err.Error() != "busy" {
		t.Errorf("%v", err)
	}
	if out, err := stopMount(t.Context(), r, true); err != nil || out.Left != 2 {
		t.Errorf("%+v %v", out, err)
	}
	if _, err := stopMount(t.Context(), r, true); err == nil || calls != 2 {
		t.Errorf("stopped twice: %v, %d calls", err, calls)
	}
	r.Key = "guess"
	if _, ok := r.live(t.Context()); ok {
		t.Error("answered without the key")
	}
}

func TestMountStatusWords(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		m    statusMount
		want string
	}{
		{statusMount{Mounted: true, mountState: mountState{Status: vfs.Status{State: vfs.Connected}}}, "Connected. Everything is saved on the server."},
		{statusMount{Mounted: true, mountState: mountState{Status: vfs.Status{State: vfs.Connected, Unsent: 1, UnsentPaths: []string{"a"}}}}, "On the way to the server: 1 change (a)."},
		{statusMount{Mounted: true, mountState: mountState{Status: vfs.Status{State: vfs.Offline, Since: now, Error: "Cannot reach it.", Unsent: 5, UnsentPaths: []string{"a", "b", "c", "d"}}}},
			"Not sent yet: 5 changes (a, b, c and 2 more). Kept here, and sent once this computer is connected again."},
		{statusMount{Mounted: true, mountState: mountState{Status: vfs.Status{State: vfs.Connected, Unsent: 2, Refused: 1, UnsentPaths: []string{"a", "b"}, Problems: []vfs.Problem{{Path: "a", Message: "No."}}}}},
			"On the way to the server: 1 change (b).\n  Cannot save a: No."},
		{statusMount{Mounted: true, mountState: mountState{Status: vfs.Status{State: vfs.Connected, Unsent: 1, Refused: 1, UnsentPaths: []string{"a"}, Problems: []vfs.Problem{{Path: "a", Message: "No."}}}}},
			"Connected. Everything else is saved on the server.\n  Cannot save a: No."},
		{statusMount{Unsent: []string{"a\x1b[31m"}}, "Not sent yet: 1 change (a[31m)."},
		{statusMount{mountState: mountState{Drive: "team"}, Login: "https://drive.example", Unsent: []string{"a"}, again: "bonito mount team"}, "To send it, run bonito login https://drive.example and then bonito mount team."},
		{statusMount{Mounted: true, mountState: mountState{Drive: "team/my draft", Status: vfs.Status{State: vfs.Closed}}}, "bonito draft reopen 'team/my draft' brings it back."},
		{statusMount{Mounted: true, driveID: "dft_original", mountState: mountState{Server: "local", Drive: "Design Team/edit", Status: vfs.Status{State: vfs.Closed}}}, "bonito draft reopen dft_original --drive 'local/Design Team' brings it back."},
		{statusMount{Mounted: true, mountState: mountState{Status: vfs.Status{State: vfs.Connected, Held: []vfs.Held{{ID: "hold_1", Files: 1}}}}}, "A delete of 1 file waits for a person, as Bonito asks before many files go. To delete: bonito approve hold_1. To keep: bonito approve --refuse hold_1"},
		{statusMount{Mounted: true, mountState: mountState{Status: vfs.Status{State: vfs.Connected, Local: 5, LocalPaths: []string{".env", "a", "b", "c"}}}}, "Only on this computer: .env, a, b and 2 more."},
		{statusMount{Mounted: true, mountState: mountState{Status: vfs.Status{State: vfs.Connected, Conflicts: []string{"a (conflict)"}}}}, "Take what you need from the copy, then delete it:\n    a (conflict)\n"},
	} {
		var out strings.Builder
		if c.m.print(&out); !strings.Contains(out.String(), c.want) {
			t.Errorf("%q is not in %q", c.want, out.String())
		}
	}
}

func TestMountsOfOthersAreApart(t *testing.T) {
	seen := map[string]string{}
	for _, r := range []mountRecord{{}, {As: "claude"}, {As: "codex"}, {Token: "sum"}, {Token: "other"}, {As: "claude", Prefix: "docs"}, {Prefix: "docs"}} {
		key := mountKey("drv_1", r.Prefix, r.who())
		if was, ok := seen[key]; ok {
			t.Errorf("%q and %q share the folder %s", was, r.who(), key)
		}
		seen[key] = r.who()
	}
	dir := t.TempDir()
	for key, who := range seen {
		r := mountRecord{Drive: "team", As: who, state: filepath.Join(dir, mountsFolder, key)}
		if err := errors.Join(os.MkdirAll(r.state, 0o700), r.save()); err != nil {
			t.Fatal(err)
		}
	}
	// The Mac app and the login job look after the folders of the person.
	if mine, all := mountRecords(dir), everyMount(dir); len(mine) != 2 || len(all) != 7 {
		t.Errorf("%d of the person, %d in all", len(mine), len(all))
	}
}
