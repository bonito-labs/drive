package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestGetFileAndRevision(t *testing.T) {
	r := newRig(t)
	t.Chdir(t.TempDir())
	r.write("docs/notes", "one\n")
	r.write("docs/notes", "two\n")
	data := strings.Repeat("\x00\xff", api.BlockSize/2) + "tail"
	big := r.write("docs/big", data)
	r.write("docs/empty", "")
	r.expect(0, "notes rev 2\n", "", "get", "docs/notes")
	r.expect(0, "old rev 1\n", "", "get", "--rev", "1", "docs/notes", "old")
	r.expect(0, "empty rev 4\n", "", "get", "docs/empty", ".")
	status, out, errOut := r.cli("", "get", "--json", "docs/big", "binary")
	var got struct {
		Path, ID, Local string
		Rev, Size       int64
	}
	if status != 0 || errOut != "" || json.Unmarshal([]byte(out), &got) != nil || got.Path != "docs/big" || got.ID != big.ID || got.Rev != big.Rev || got.Local != "binary" || got.Size != int64(len(data)) {
		t.Fatalf("get --json: %d %q %q", status, out, errOut)
	}
	r.expect(ExitConflict, "", "already there", "get", "--rev", "1", "docs/notes")
	r.expect(ExitNotFound, "", "has no rev 9", "get", "--rev", "9", "docs/notes", "missing")
	r.expect(ExitNotFound, "", "absent:", "get", "absent")
	r.expect(ExitUsage, "", "--replace", "get", "--replace", "docs/notes", "old")
	r.expect(ExitUsage, "", "--rev needs", "get", "--rev", "0", "docs/notes")
	r.expect(ExitUsage, "", "bonito cat", "get", "docs/notes", "-")
	r.expect(ExitFailed, "", "folder", "get", "docs")
	r.expect(ExitFailed, "", "unknown", "get", "docs/notes", "unknown/")
	getFiles(t, map[string]string{"notes": "two\n", "old": "one\n", "binary": data, "empty": ""})
}

func getFiles(t *testing.T, want map[string]string) {
	t.Helper()
	items, err := os.ReadDir(".")
	if err != nil || len(items) != len(want) {
		t.Fatalf("unexpected files %v: %v", items, err)
	}
	for p, data := range want {
		if got, err := os.ReadFile(p); err != nil || string(got) != data {
			t.Fatalf("%s: got %d bytes, expected %d: %v", p, len(got), len(data), err)
		}
	}
}

type getBlock struct {
	api.Drive
	answer func() (io.ReadCloser, error)
}

func (d getBlock) ReadBlock(context.Context, string, int64, int64) (io.ReadCloser, error) {
	return d.answer()
}

func TestGetLeavesNoPartialFile(t *testing.T) {
	r := newRig(t)
	r.write("notes", "one\n")
	real := r.drive
	for _, kind := range []string{"lost", "denied", "short", "damaged", "stopped", "late stop"} {
		t.Run(kind, func(t *testing.T) {
			t.Chdir(t.TempDir())
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			status := ExitFailed
			want := "was not saved"
			if kind == "denied" {
				status = ExitDenied
			}
			if kind == "stopped" || kind == "late stop" {
				want = "Stopped before saving"
			}
			r.drive = getBlock{real, func() (io.ReadCloser, error) {
				items, err := os.ReadDir(".")
				if err != nil || len(items) != 1 || !strings.HasPrefix(items[0].Name(), exportTemp) {
					t.Errorf("expected only a temporary file, got %v: %v", items, err)
				}
				switch kind {
				case "lost":
					return nil, api.Errorf(api.CodeUnavailable, "No connection.")
				case "denied":
					return nil, api.Errorf(api.CodeForbidden, "No permission.")
				case "short":
					return io.NopCloser(strings.NewReader("on")), nil
				case "damaged":
					return io.NopCloser(strings.NewReader("bad\n")), nil
				case "stopped":
					cancel()
					return nil, context.Canceled
				default:
					cancel()
					return io.NopCloser(strings.NewReader("one\n")), nil
				}
			}}
			var out, diagnostics bytes.Buffer
			env := Env{Stdout: &out, Stderr: &diagnostics, Getenv: func(string) string { return "" }}
			if got := run(ctx, env, []string{"get", "notes"}); got != status || out.Len() != 0 || !strings.Contains(diagnostics.String(), want) {
				t.Errorf("status %d, stdout %q, stderr %q", got, out.String(), diagnostics.String())
			}
			getFiles(t, nil)
		})
	}
}

func TestGetLeavesExistingNamesAlone(t *testing.T) {
	r := newRig(t)
	r.write("notes", "theirs")
	t.Chdir(t.TempDir())
	if err := errors.Join(os.WriteFile("mine", []byte("original"), 0o600), os.Mkdir("folder", 0o700)); err != nil {
		t.Fatal(err)
	}
	r.expect(ExitConflict, "", "already there", "get", "notes", "mine")
	if err := os.Symlink("mine", "link"); err != nil {
		t.Skip("links unavailable", err)
	}
	if err := errors.Join(os.Symlink("missing", "dangling"), os.Symlink("folder", "alias")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"link", "dangling", "alias", "alias/"} {
		r.expect(ExitConflict, "", "already there", "get", "notes", p)
	}
	r.expect(ExitConflict, "", "Choose the actual folder or a new file name.", "get", "notes", "alias/")
	for path, to := range map[string]string{"link": "mine", "dangling": "missing", "alias": "folder"} {
		if after, err := os.Readlink(path); err != nil || after != to {
			t.Fatal("link changed:", path, err)
		}
	}
	if got, err := os.ReadFile("mine"); err != nil || string(got) != "original" {
		t.Fatal("existing contents changed", err)
	}
	if _, err := os.Lstat("missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("wrote through a broken link", err)
	}
	if files, err := os.ReadDir("folder"); err != nil || len(files) != 0 {
		t.Fatal("wrote through a folder link", err)
	}
	out := filepath.Join("folder", "notes")
	r.expect(0, out+" rev 1\n", "", "get", "notes", "folder")
	r.expect(ExitConflict, "", "already there", "get", "notes", "folder")
}

func TestGetDoesNotReplaceLateArrivals(t *testing.T) {
	r := newRig(t)
	r.write("notes", "theirs")
	real := r.drive
	for _, kind := range []string{"file", "link", "folder"} {
		t.Run(kind, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if kind == "link" {
				if err := os.Symlink("missing", filepath.Join(t.TempDir(), "probe")); err != nil {
					t.Skip("links unavailable", err)
				}
			}
			r.drive = getBlock{real, func() (io.ReadCloser, error) {
				var err error
				switch kind {
				case "file":
					err = os.WriteFile("out", []byte("mine"), 0o600)
				case "link":
					err = os.Symlink("missing", "out")
				case "folder":
					err = os.Mkdir("out", 0o700)
				}
				return io.NopCloser(strings.NewReader("theirs")), err
			}}
			r.expect(ExitConflict, "", "already there", "get", "notes", "out")
			info, err := os.Lstat("out")
			if err != nil {
				t.Fatal(err)
			}
			if items, err := os.ReadDir("."); err != nil || len(items) != 1 {
				t.Fatal("temporary files left behind", err)
			}
			switch kind {
			case "file":
				getFiles(t, map[string]string{"out": "mine"})
			case "link":
				if to, err := os.Readlink("out"); err != nil || to != "missing" {
					t.Fatal("late link changed", err)
				}
			case "folder":
				if !info.IsDir() {
					t.Fatal("late folder changed")
				}
			}
		})
	}
}

func TestGetChecksImplicitNames(t *testing.T) {
	for _, name := range []string{".git", ".GIT", "git~1", ".hg"} {
		if _, err := savePlace("", "d/"+name); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestGetPrivateFileModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix permissions")
	}
	r := newRig(t)
	t.Chdir(t.TempDir())
	for _, executable := range []bool{false, true} {
		name, mode := "note", fs.FileMode(0o600)
		if executable {
			name, mode = "tool", 0o700
		}
		_, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
			{Kind: api.OpPut, Path: name, Exec: executable, Content: &api.Content{Size: 1, Inline: []byte("x")}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if status, _, msg := r.cli("", "get", name); status != 0 {
			t.Fatal(msg)
		}
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != mode {
			t.Errorf("wrong local mode for %s: %v %v", name, info, err)
		}
	}
}

func TestGetRecordsTheRead(t *testing.T) {
	d := newDesk(t)
	d.at("team", "in.csv", "1\n")
	d.vars["BONITO_SESSION"] = "s/1"
	d.ok("get", "in.csv", filepath.Join(t.TempDir(), "in.csv"))
	d.at("team", "report.md", "1 in all\n")
	d.exits(0, "same      in.csv", "history", "--inputs", "report.md")
}

type noGetReport struct{}

func (noGetReport) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestGetReportsSavedAfterOutputFailure(t *testing.T) {
	r := newRig(t)
	t.Chdir(t.TempDir())
	r.write("notes", "theirs")
	for _, args := range [][]string{{"get", "notes", "out"}, {"get", "--json", "notes", "json"}} {
		name := args[len(args)-1]
		var msg strings.Builder
		env := Env{Stdout: noGetReport{}, Stderr: &msg, Getenv: func(string) string { return "" }}
		status := run(t.Context(), env, args)
		if status != ExitFailed || !strings.Contains(msg.String(), name+" was saved") || !strings.Contains(msg.String(), io.ErrClosedPipe.Error()) {
			t.Errorf("status %d, stderr %q", status, msg.String())
		}
		if b, err := os.ReadFile(name); err != nil || string(b) != "theirs" {
			t.Fatal("expected a complete local copy", err)
		}
	}
}
