package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/mount/points"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

// pretend is a mount as the rest of bonito sees it, without a folder.
func pretend(t *testing.T, c computer, id, folder, instance string) (r mountRecord, stops *[]stopRequest) {
	t.Helper()
	stops = &[]stopRequest{}
	s := httptest.NewServer(control("key "+id, func() mountState { return mountState{Folder: folder} }, func(req stopRequest) stopReply {
		*stops = append(*stops, req)
		return stopReply{}
	}))
	t.Cleanup(s.Close)
	r = mountRecord{Drive: "Drive " + id, DriveID: id, Folder: folder, Address: strings.TrimPrefix(s.URL, "http://"),
		Key: "key " + id, Instance: instance, state: filepath.Join(c["BONITO_HOME"], mountsFolder, id)}
	saveRecord(t, r)
	return r, stops
}

func saveRecord(t *testing.T, r mountRecord) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(r.state, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
}

func damageConfig(t *testing.T, c computer) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(c["BONITO_HOME"], "config.json"), []byte("{ no"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUnmountWithDamagedConfig(t *testing.T) {
	c := newComputer(t)
	mine, stops := pretend(t, c, "d1", filepath.Join(t.TempDir(), "Mine"), "one")
	other, otherStops := pretend(t, c, "d2", filepath.Join(t.TempDir(), "Other"), "two")
	keepMount(mine.state)
	keepMount(other.state)
	damageConfig(t, c)

	for _, args := range [][]string{{}, {"--all"}, {"--keep"}, {"--keep", "--all"}, {"--keep", mine.Drive}, {"--", mine.Folder}} {
		if r := c.run(append([]string{"unmount"}, args...)...); r.status == 0 || !strings.Contains(r.errOut, "is damaged") {
			t.Errorf("%q: %+v", args, r)
		}
	}
	if r := c.run("unmount", "--keep", "--", mine.Folder+"-not"); r.status == 0 || !strings.Contains(r.errOut, "is not mounted") {
		t.Errorf("another folder: %+v", r)
	}
	if len(*stops) != 0 {
		t.Fatalf("stopped too early: %v", *stops)
	}
	if r := c.ok(t, "unmount", "--keep", "--", mine.Folder); !strings.Contains(r.out, "Unmounted "+mine.Folder) {
		t.Errorf("%+v", r)
	}
	if len(*stops) != 1 || len(*otherStops) != 0 {
		t.Errorf("stopped %v and %v", *stops, *otherStops)
	}
	if !keptMount(mine.state) || !keptMount(other.state) {
		t.Error("a mount will not come back at login")
	}
}

func TestUnmountWithDamagedConfigLeavesOthersAlone(t *testing.T) {
	c := newComputer(t)
	folder := filepath.Join(t.TempDir(), "Drive")
	r, stops := pretend(t, c, "d1", folder, "one")
	r.Key = "not the key of what listens there now"
	saveRecord(t, r)
	if err := os.WriteFile(filepath.Join(r.state, "files", "mounted"), fmt.Appendf(nil, `{"id": "old", "dir": %q, "mode": 448}`, folder), 0o600); err != nil {
		t.Fatal(err)
	}
	defer func(old func() ([]points.Point, error)) { points.List = old }(points.List)
	points.List = func() ([]points.Point, error) {
		return []points.Point{{ID: "disk", Dir: "/"}, {ID: "another", Dir: folder, Ours: true}}, nil
	}
	damageConfig(t, c)
	if r := c.run("unmount", "--keep", "--force", "--", folder); strings.Contains(r.out+r.errOut, "umount") || len(*stops) != 0 {
		t.Errorf("%+v, stops %v", r, *stops)
	}
}

func TestUnmountInstance(t *testing.T) {
	c := newComputer(t)
	r, stops := pretend(t, c, "d1", filepath.Join(t.TempDir(), "Drive"), "one")
	keepMount(r.state)
	refused := func(why string, args ...string) {
		t.Helper()
		out := c.run(append([]string{"unmount"}, args...)...)
		if out.status == 0 || !strings.Contains(out.errOut, why) || len(*stops) != 0 || !keptMount(r.state) {
			t.Errorf("%q: %+v, stops %v, kept %v", args, out, *stops, keptMount(r.state))
		}
	}
	const other = "Cannot verify this mount instance"
	refused(other, "--if-instance=two", r.Folder)
	refused(other, "--if-instance=two", "--force", r.Folder)
	refused(other, "--if-instance=two", "--keep", r.Folder)
	refused("is not mounted", "--if-instance=one", r.Folder+"-not")
	refused("supply the mount instance", "--if-instance=", r.Folder)
	refused("name the folder", "--if-instance=one")
	refused("type it as", "--if-instance=one", "--all", r.Folder)
	r.Instance = "" // a mount that an older bonito started
	saveRecord(t, r)
	refused(other, "--if-instance=one", r.Folder)
	r.Instance = "one"
	saveRecord(t, r)

	damageConfig(t, c)
	refused(other, "--if-instance=two", "--keep", "--", r.Folder)
	c.ok(t, "unmount", "--if-instance=one", "--keep", "--force", "--", r.Folder)
	if len(*stops) != 1 || !(*stops)[0].Force || !keptMount(r.state) {
		t.Errorf("stops %v, kept %v", *stops, keptMount(r.state))
	}
}

// A drive that is not mounted now stays wanted at login: it has no instance.
func TestUnmountInstanceForgetsNothing(t *testing.T) {
	c := newComputer(t)
	r := mountRecord{Drive: "Drive", DriveID: "d1", Folder: filepath.Join(t.TempDir(), "Drive"), state: filepath.Join(c["BONITO_HOME"], mountsFolder, "d1")}
	saveRecord(t, r)
	keepMount(r.state)
	if out := c.run("unmount", "--if-instance=one", r.Folder); out.status == 0 || !keptMount(r.state) {
		t.Errorf("%+v, kept %v", out, keptMount(r.state))
	}
}

// Of two records for a folder, one left by a crash, the instance finds the right one.
func TestUnmountInstanceAmongTwo(t *testing.T) {
	c := newComputer(t)
	folder := filepath.Join(t.TempDir(), "Drive")
	_, one := pretend(t, c, "d1", folder, "one")
	_, two := pretend(t, c, "d2", folder, "two")
	c.ok(t, "unmount", "--if-instance=two", folder)
	if len(*one) != 0 || len(*two) != 1 {
		t.Errorf("stops %v and %v", *one, *two)
	}
}

func TestUnmountDeadInstance(t *testing.T) {
	c := newComputer(t)
	r := mountRecord{Drive: "Drive", DriveID: "d1", Folder: filepath.Join(t.TempDir(), "Drive"), Address: "127.0.0.1:1", Key: "old", Instance: "one",
		PID: 1 << 30, state: filepath.Join(c["BONITO_HOME"], mountsFolder, "d1")}
	saveRecord(t, r)
	files := filepath.Join(r.state, "files")

	// Something holds the folder: a new mount that has not said who it is.
	lock, err := vfs.Lock(files)
	if err != nil {
		t.Fatal(err)
	}
	if out := c.run("unmount", "--if-instance=one", "--force", r.Folder); out.status == 0 || !strings.Contains(out.errOut, "mounted again") {
		t.Errorf("%+v", out)
	}
	journal := filepath.Join(files, "journal.db")
	if err := os.WriteFile(journal, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out := c.run("unmount", "--if-instance=one", "--force", r.Folder); out.status == 0 || !strings.Contains(out.errOut, "Cannot verify this mount instance") {
		t.Errorf("%+v", out)
	}
	lock.Close()
	os.Remove(journal)

	// The drive was mounted again after the record was read.
	again := r
	again.Key, again.Instance = "new", "two"
	saveRecord(t, again)
	if _, err := stopMount(context.Background(), r, true); err == nil || !strings.Contains(err.Error(), "mounted again") {
		t.Errorf("%v", err)
	}
	if now, err := readMount(r.state); err != nil || now.Instance != "two" || now.Key != "new" {
		t.Errorf("%+v %v", now, err)
	}

	saveRecord(t, r)
	c.ok(t, "unmount", "--if-instance=one", r.Folder)
	if now, err := readMount(r.state); err != nil || now.Address != "" || now.Instance != "" {
		t.Errorf("%+v %v", now, err)
	}
}

// Who only looks at a mount does not learn its instance, so cannot take it for its own.
func TestStatusHidesInstance(t *testing.T) {
	c := newComputer(t)
	pretend(t, c, "d1", filepath.Join(t.TempDir(), "Drive"), "secretly-one")
	out := c.run("status", "--json").out
	var got struct{ Mounts []map[string]any }
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got.Mounts) != 1 || strings.Contains(out, "secretly-one") {
		t.Errorf("%s %v", out, err)
	}
}

func TestUsualConfigDir(t *testing.T) {
	home := t.TempDir()
	for _, vars := range []computer{
		{"BONITO_HOME": filepath.Join(home, "b"), "HOME": home},
		{"HOME": home},
		{"HOME": home, "XDG_CONFIG_HOME": filepath.Join(home, "x")},
		{"HOME": home, "XDG_CONFIG_HOME": "relative"},
		{"XDG_CONFIG_HOME": filepath.Join(home, "x")},
		{"AppData": filepath.Join(home, "a")},
		{},
	} {
		get := func(k string) string { return vars[k] }
		want := ""
		if c, err := config.Load(get); err == nil {
			want = c.Dir()
		}
		if got := usualConfigDir(Env{Getenv: get}); got != want {
			t.Errorf("%s %v: %q, config.Load has %q", runtime.GOOS, vars, got, want)
		}
	}
}
