package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// duringBlock does something in the export folder once the new version of a file
// is being read, which is after export looked at what is there.
type duringBlock struct {
	api.Drive
	hash string
	do   func() error
}

func (d duringBlock) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	if hash == d.hash {
		if err := d.do(); err != nil {
			return nil, err
		}
	}
	return d.Drive.ReadBlock(ctx, hash, offset, length)
}

// What someone saves in the folder while the new version of that file is on its
// way is not lost, and everything else is still brought up to date.
func TestExportKeepsWhatIsSavedMeanwhile(t *testing.T) {
	const older, newer = "version one", "version two, from the drive"
	for _, tc := range []struct {
		name  string
		fresh bool // the drive did not have the file before
		do    func(file string) error
		file  string // what file has after the export
		aside string // what file.aside has
	}{
		{name: "untouched", do: func(string) error { return nil }, file: newer},
		{name: "same content saved again", do: func(file string) error {
			return os.WriteFile(file, []byte(older), 0o644)
		}, file: newer},
		{name: "edited", do: func(file string) error {
			return os.WriteFile(file, []byte("mine"), 0o644)
		}, file: "mine"},
		{name: "edited, same size and time", do: func(file string) error {
			info, err := os.Stat(file)
			if err != nil {
				return err
			}
			return errors.Join(os.WriteFile(file, []byte("version 1!!"), 0o644), os.Chtimes(file, info.ModTime(), info.ModTime()))
		}, file: "version 1!!"},
		{name: "another file put in its place", do: func(file string) error {
			return errors.Join(os.WriteFile(file+".new", []byte("mine"), 0o644), os.Rename(file+".new", file))
		}, file: "mine"},
		{name: "new here", fresh: true, do: func(file string) error {
			return os.WriteFile(file, []byte("mine"), 0o644)
		}, file: "mine"},
		{name: "edited and renamed", do: func(file string) error {
			return errors.Join(os.WriteFile(file, []byte("mine"), 0o644), os.Rename(file, file+".aside"))
		}, file: newer, aside: "mine"},
		{name: "deleted", do: os.Remove, file: newer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.write("docs/other.txt", "other one")
			if !tc.fresh {
				r.write("docs/a.txt", older)
			}
			dir := filepath.Join(t.TempDir(), "copy")
			export := func() (int, exportSummary) {
				t.Helper()
				status, out, errOut := r.cli("", "export", "--json", dir)
				var s exportSummary
				if err := json.Unmarshal([]byte(out), &s); err != nil {
					t.Fatalf("%d %q %q", status, out, errOut)
				}
				return status, s
			}
			if status, s := export(); status != 0 {
				t.Fatalf("first: %d %+v", status, s)
			}
			file := filepath.Join(dir, "docs", "a.txt")
			if err := os.WriteFile(filepath.Join(dir, "docs", "local.txt"), []byte("only here"), 0o644); err != nil {
				t.Fatal(err)
			}
			r.write("docs/a.txt", newer)
			r.write("docs/other.txt", "other two")

			want := map[string]string{"a.txt": tc.file, "other.txt": "other two", "local.txt": "only here"}
			if tc.aside != "" {
				want["a.txt.aside"] = tc.aside
			}
			check := func(when string, status int, s exportSummary) {
				t.Helper()
				var kept []string
				code := 0
				if want["a.txt"] != newer {
					kept, code = []string{"docs/a.txt"}, ExitFailed
				}
				if status != code || !slices.Equal(s.Kept, kept) || len(s.Failed) != 0 {
					t.Errorf("%s: status %d, kept %q, failed %v", when, status, s.Kept, s.Failed)
				}
				entries, err := os.ReadDir(filepath.Join(dir, "docs"))
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range entries {
					if _, ok := want[e.Name()]; !ok {
						t.Errorf("%s: left %s", when, e.Name())
					}
				}
				for name, text := range want {
					if data, err := os.ReadFile(filepath.Join(dir, "docs", name)); err != nil || string(data) != text {
						t.Errorf("%s: %s has %q, want %q: %v", when, name, data, text, err)
					}
				}
			}
			ran := 0
			do := sync.OnceValue(func() error { ran++; return tc.do(file) })
			plain := r.drive
			r.drive = duringBlock{plain, api.HashBlock([]byte(newer)), do}
			status, s := export()
			if ran != 1 {
				t.Fatalf("the new version was read %d times", ran)
			}
			check("meanwhile", status, s)
			r.drive = plain
			status, s = export()
			check("again", status, s)
			if tc.file == newer {
				return
			}
			// Out of the way, it makes room for the version of the drive.
			if err := os.Rename(file, file+".mine"); err != nil {
				t.Fatal(err)
			}
			want["a.txt"], want["a.txt.mine"] = newer, tc.file
			status, s = export()
			check("moved away", status, s)
		})
	}
}

// If the download fails too, the edit is still there and still not replaced by
// the next run.
func TestExportKeepsWhatIsSavedBeforeAFailedRead(t *testing.T) {
	r := newRig(t)
	r.write("a.txt", "one")
	dir := filepath.Join(t.TempDir(), "copy")
	if status, out, errOut := r.cli("", "export", dir); status != 0 {
		t.Fatalf("first: %d %q %q", status, out, errOut)
	}
	r.write("a.txt", "two")
	file := filepath.Join(dir, "a.txt")
	plain := r.drive
	r.drive = duringBlock{plain, api.HashBlock([]byte("two")), func() error {
		return errors.Join(os.WriteFile(file, []byte("mine"), 0o644), api.Errorf(api.CodeForbidden, "not readable"))
	}}
	for _, when := range []string{"failed", "again"} {
		status, _, errOut := r.cli("", "export", dir)
		if data, err := os.ReadFile(file); status != ExitFailed || err != nil || string(data) != "mine" {
			t.Errorf("%s: %d %q, the file has %q: %v", when, status, errOut, data, err)
		}
		r.drive = plain
	}
}

// A path can point to another file by the time we finish checking the content,
// even if the size and timestamp are the same.
func TestExportRechecksTheFileItRead(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("a", []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	seen, err := root.Lstat("a")
	if err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("new", []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := root.Chtimes("new", seen.ModTime(), seen.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := root.Rename("new", "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := exportCID(root, dir, "a", seen); !errors.Is(err, errKept) {
		t.Fatalf("file replaced during check: %v", err)
	}
}
