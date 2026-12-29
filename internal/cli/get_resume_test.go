package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// Fail the final, pinned lookup after writes have finished. That also
// exercises retrying a complete part, where no block request checks access.
type resumeDrive struct {
	api.Drive
	finalErr error
	restored bool
	bytes    atomic.Int64
}

func (d *resumeDrive) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	if rev > 0 && d.finalErr != nil {
		return api.Manifest{}, d.finalErr
	}
	return d.Drive.Manifest(ctx, id, rev)
}

func (d *resumeDrive) Info(ctx context.Context) (api.DriveInfo, error) {
	info, err := d.Drive.Info(ctx)
	if d.restored {
		info.Epoch += "new"
	}
	return info, err
}

func (d *resumeDrive) ReadBlock(ctx context.Context, h string, off, n int64) (io.ReadCloser, error) {
	d.bytes.Add(n)
	return d.Drive.ReadBlock(ctx, h, off, n)
}

func TestGetResumeRechecksBlocksAndIdentity(t *testing.T) {
	r := fileIDRig{rig: newRig(t)}
	t.Chdir(t.TempDir())
	const dest = "saved copy"
	part := getPartName(dest)
	block := strings.Repeat("a", api.BlockSize)
	data := block + strings.Repeat("b", api.BlockSize) + block + "tail"
	content, err := api.Upload(t.Context(), r.seed, strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	r.ops(api.Op{Kind: api.OpPut, Path: "image", Content: content, Exec: true})
	e, err := r.seed.Stat(t.Context(), "image")
	if err != nil {
		t.Fatal(err)
	}
	d := &resumeDrive{Drive: r.drive, finalErr: context.Canceled}
	r.drive = d
	args := []string{"get", "--resume", "--json", "--drive", "team", "image", dest}
	local := "'saved copy'"
	if runtime.GOOS == "windows" {
		local = `"saved copy"`
	}
	r.expect(ExitFailed, "", "bonito get --resume --drive drv_mem --file-id "+e.ID+" --rev 1 -- "+local, args...)
	old, err := os.Lstat(part)
	if err != nil || !old.Mode().IsRegular() || runtime.GOOS != "windows" && old.Mode().Perm() != 0o600 {
		t.Fatalf("expected private part: %v, %v", old, err)
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Fatal("published on interruption", err)
	}
	d.bytes.Store(0)
	d.finalErr = api.Errorf(api.CodeForbidden, "No permission.")
	r.expect(ExitDenied, "", "No permission", args...)
	d.finalErr = nil
	d.restored = true
	r.expect(ExitConflict, "", "this revision", args...)
	d.restored = false
	v2 := r.write("image", "replacement")
	r.expect(ExitConflict, "", "this revision", args...)
	if now, err := os.Stat(part); err != nil || !os.SameFile(now, old) || d.bytes.Load() != 0 {
		t.Fatalf("refusal changed the part or fetched data: %v, %d bytes", err, d.bytes.Load())
	}

	// A later intact copy can repair the first block locally. Only the
	// damaged middle block and short tail should cost network reads.
	f, err := os.OpenFile(part, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, a := f.WriteAt([]byte("x"), 3)
	_, b := f.WriteAt([]byte("x"), api.BlockSize+10)
	_, tail := f.WriteAt([]byte("x"), 3*api.BlockSize+1)
	if err := errors.Join(a, b, tail, f.Close()); err != nil {
		t.Fatal(err)
	}
	r.ops(api.Op{Kind: api.OpMove, ID: e.ID, Base: v2.Rev, To: "moved"}, previewPut("image", "other"))
	r.expect(0, dest+" rev 1\n", "", "get", "--resume", "--file-id", e.ID, "--rev", "1", dest)
	if n := d.bytes.Load(); n != api.BlockSize+4 {
		t.Fatalf("read %d bytes, want one block and the tail", n)
	}
	getFiles(t, map[string]string{dest: data})
	if got, err := os.Stat(dest); err != nil || runtime.GOOS != "windows" && got.Mode().Perm() != 0o700 {
		t.Fatalf("lost executable mode: %v, %v", got, err)
	}
}

func TestGetResumeLeavesOtherFilesAlone(t *testing.T) {
	r := newRig(t)
	r.write("note", "theirs")
	for _, kind := range []string{"unrelated", "link", "dangling", "directory"} {
		t.Run(kind, func(t *testing.T) {
			t.Chdir(t.TempDir())
			part := getPartName("out")
			var err error
			switch kind {
			case "unrelated":
				err = os.WriteFile(part, []byte(strings.Repeat("x", 84)), 0o600)
			case "directory":
				err = os.Mkdir(part, 0o700)
			default:
				if kind == "link" {
					if err := os.WriteFile("target", []byte("mine"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Symlink("target", part); err != nil {
					t.Skip("links unavailable", err)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(part)
			if err != nil {
				t.Fatal(err)
			}
			r.expect(ExitConflict, "", "this revision", "get", "--resume", "note", "out")
			r.expect(0, "out rev 1\n", "", "get", "note", "out")
			if now, err := os.Lstat(part); err != nil || !os.SameFile(before, now) || now.Size() != before.Size() {
				t.Fatal("changed unrelated name", err)
			}
			if kind == "link" {
				if data, err := os.ReadFile("target"); err != nil || string(data) != "mine" {
					t.Fatal("wrote through link", err)
				}
			} else if kind == "dangling" {
				if _, err := os.Stat("target"); !os.IsNotExist(err) {
					t.Fatal("created through link", err)
				}
			}
		})
	}
}

func TestGetResumeLateChanges(t *testing.T) {
	r := newRig(t)
	r.write("note", "theirs")
	real := r.drive
	kinds := []string{"destination", "part"}
	if runtime.GOOS != "windows" { // Windows does not allow moving an open temporary file.
		kinds = append(kinds, "temporary")
	}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			t.Chdir(t.TempDir())
			name := "out"
			if err := os.Symlink("missing", "probe"); err != nil {
				t.Skip("links unavailable", err)
			}
			if kind == "part" {
				name = getPartName("out")
				r.drive = &resumeDrive{Drive: real, finalErr: api.Errorf(api.CodeUnavailable, "Disconnected.")}
				r.expect(ExitFailed, "", "Progress saved", "get", "--resume", "note", "out")
				f, err := os.OpenFile(name, os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.WriteAt([]byte("x"), 0)
				if err := errors.Join(err, f.Close()); err != nil {
					t.Fatal(err)
				}
			}
			r.drive = getBlock{real, func() (io.ReadCloser, error) {
				if kind == "temporary" {
					matches, err := filepath.Glob(exportTemp + "*")
					if err != nil || len(matches) != 1 {
						return nil, errors.New("missing temporary file")
					}
					name = matches[0]
				}
				if kind != "destination" {
					if err := os.Rename(name, "previous"); err != nil {
						return nil, err
					}
				}
				err := os.Symlink("missing", name)
				return io.NopCloser(strings.NewReader("theirs")), err
			}}
			switch kind {
			case "part":
				r.expect(0, "out rev 1\n", "left alone", "get", "--resume", "note", "out")
			case "destination":
				r.expect(ExitConflict, "", "already there", "get", "--resume", "note", "out")
			case "temporary":
				r.expect(ExitConflict, "", "temporary file changed", "get", "--resume", "note", "out")
			}
			if to, err := os.Readlink(name); err != nil || to != "missing" {
				t.Fatal("late link changed", name, err)
			}
			if kind == "temporary" {
				if _, err := os.Lstat("out"); !os.IsNotExist(err) {
					t.Fatal("published substituted file", err)
				}
			}
		})
	}
}

func TestGetResumeMovedDestination(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows may hold the open folder in place")
	}
	r := newRig(t)
	t.Chdir(t.TempDir())
	e := r.write("file", "bytes")
	if err := os.Mkdir("folder", 0o700); err != nil {
		t.Fatal(err)
	}
	r.drive = duringBlock{r.drive, e.CID, func() error {
		if err := os.Rename("folder", "old"); err != nil {
			return err
		}
		return os.Mkdir("folder", 0o700)
	}}
	r.expect(ExitConflict, "", "folder changed", "get", "--resume", "file", "folder")
	for _, dir := range []string{"folder", "old"} {
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Errorf("%s: %v, %v", dir, entries, err)
		}
	}
}

func TestGetResumeChecksPathManifest(t *testing.T) {
	r := newRig(t)
	t.Chdir(t.TempDir())
	r.write("image", "original")
	other := r.write("other", "replacement")
	r.drive = latestFileReply{r.drive, other.ID}
	r.expect(ExitFailed, "", "different file", "get", "--resume", "image", "out")
	getFiles(t, nil)
}
