package points

import (
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestMountinfo(t *testing.T) {
	got := mountinfo(`22 1 0:5 / /mnt/a\040b rw shared:1 - fuse.bonito Team rw
23 1 0:6 / /mnt/c rw - fuse.sshfs host rw
damaged
`)
	want := []Point{{"0:5", "/mnt/a b", true}, {"0:6", "/mnt/c", false}}
	if !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
}

func TestMine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows shows no drive as a folder")
	}
	table := []Point{
		{"disk1", "/", false}, {"ours", "/no/a", true}, {"disk2", "/no/disk", false},
		{"below", "/no/b", true}, {"usb", "/no/b", false}, {"old", "/no/c", true}, {"new", "/no/c", true},
	}
	defer func(old func() ([]Point, error)) { List = old }(List)
	List = func() ([]Point, error) { return table, nil }
	for id, want := range map[string]string{"ours": "/no/a", "new": "/no/c", "gone": "", "disk1": "", "disk2": "", "": ""} {
		if dir, err := Mine(id); dir != want || err != nil {
			t.Errorf("%q: %q %v, want %q", id, dir, err, want)
		}
	}
	for _, id := range []string{"below", "old"} {
		if dir, err := Mine(id); dir != "" || err == nil {
			t.Errorf("%s is covered, and unmounting %q would take the other away", id, dir)
		}
	}
	for dir, want := range map[string]string{"/no/a/x/y": "ours", "/no/a": "", "/no/disk/x": "", "/no/b/x": "", "/no/c/x": "new"} {
		if p, _, err := Around(filepath.FromSlash(dir)); p.ID != want || err != nil {
			t.Errorf("%s: %+v %v", dir, p, err)
		}
	}
}
