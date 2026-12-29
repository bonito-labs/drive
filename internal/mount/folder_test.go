//go:build darwin || linux

package mount

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/mount/points"
)

func mounts(t *testing.T, table ...points.Point) {
	old := points.List
	t.Cleanup(func() { points.List = old })
	points.List = func() ([]points.Point, error) {
		return append([]points.Point{{ID: "disk", Dir: "/"}}, table...), nil
	}
}

func TestFolderRules(t *testing.T) {
	top := real(t.TempDir())
	home := filepath.Join(top, "people", "ada")
	for _, dir := range []string{home, filepath.Join(top, "live"), filepath.Join(top, "usb")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := func(to, name string) string {
		if err := os.Symlink(to, filepath.Join(top, name)); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(top, name)
	}
	t.Setenv("HOME", home)
	live := filepath.Join(top, "live")
	mounts(t, points.Point{ID: "team", Dir: live, Ours: true}, points.Point{ID: "usb", Dir: filepath.Join(top, "usb")})
	state := t.TempDir()

	for dir, want := range map[string]string{
		"/": "belongs to the system", "//": "belongs to the system", "/usr": "belongs to the system", "/usr/": "belongs to the system",
		"/usr/share/x": "belongs to the system", "/etc/x": "belongs to the system", "/tmp": "belongs to the system",
		"/var": "belongs to the system", "/dev/x": "belongs to the system", link("/", "slash"): "belongs to the system",
		link("/usr", "usr") + "/x/y": "belongs to the system",
		home:                         "is your home folder", home + "/.": "is your home folder", link(home, "me"): "is your home folder",
		filepath.Dir(home):              "holds your home folder",
		live:                            "already mounted",
		link(live, "alias"):             "already mounted",
		filepath.Join(top, "usb"):       "already mounted",
		filepath.Join(live, "a"):        "is inside",
		filepath.Join(live, "a/b/c"):    "is inside",
		filepath.Join(top, "alias/a/b"): "is inside",
		filepath.Join(top, "new/x"):     "",
		filepath.Join(top, "live2"):     "",
		filepath.Join(top, "usb/x"):     "",
		filepath.Join(home, "Bonito/T"): "",
		"/usr/local/team":               "",
	} {
		err := free(dir)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v, want %q", dir, err, want)
		}
	}
	if _, err := Start(t.Context(), Options{Dir: "/", State: filepath.Join(state, "s")}); err == nil || !strings.Contains(err.Error(), "belongs to the system") {
		t.Errorf("Start in /: %v", err)
	}
	if _, err := os.Stat(filepath.Join(state, "s")); err == nil {
		t.Error("Start made its private folder before it refused")
	}
}

// What a crash left behind is ours to take away, and nothing else is.
func TestClearLeavesOthers(t *testing.T) {
	state, dir := t.TempDir(), filepath.Join(real(t.TempDir()), "x")
	data, _ := json.Marshal(below{ID: "old", Dir: dir, Mode: 0o700})
	if err := os.WriteFile(filepath.Join(state, mountedFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	mounts(t, points.Point{ID: "other", Dir: dir, Ours: true}, points.Point{ID: "old", Dir: dir})
	if err := Clear(t.Context(), state); err != nil {
		t.Error(err)
	}
	if err := Allowed(dir); err == nil {
		t.Error("the mount of someone else was taken for the one left behind")
	}
	if err := Detach(t.Context(), dir, true); err == nil || !strings.Contains(err.Error(), "was not mounted by Bonito") {
		t.Errorf("Detach: %v", err)
	}
	if err := Detach(t.Context(), "/", true); err == nil {
		t.Error("Detach would have unmounted /")
	}
}
