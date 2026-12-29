package store

import (
	"bytes"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestBackupCheckedBlockPermissions(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires owner permission checks")
	}
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	data := noise(100 << 10)
	content := send(t, d, data)
	save(t, d, "large", 0, content)
	hash := content.Blocks[0]
	source := s.blobs.(*Disk).file(hash)
	for _, kind := range []string{"destination", "source", "directory"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := s.Backup(bg, dir, false); err != nil {
				t.Fatal(err)
			}
			dest := (&Disk{dir: filepath.Join(dir, "blocks")}).file(hash)
			rotten := bytes.Clone(data)
			rotten[0] ^= 1
			leaveFile(t, rotten, dest)
			before := filesIn(t, dir)
			blocked, mode, reset := dest, fs.FileMode(0), fs.FileMode(0o600)
			switch kind {
			case "source":
				blocked = source
			case "directory":
				blocked, mode, reset = filepath.Dir(dest), 0o500, 0o700
			}
			if err := os.Chmod(blocked, mode); err != nil {
				t.Fatal(err)
			}
			defer os.Chmod(blocked, reset)
			if kind != "directory" {
				if _, err := os.ReadFile(blocked); !errors.Is(err, fs.ErrPermission) {
					t.Fatal("the fixture must deny reads:", err)
				}
			}
			got, err := s.Backup(bg, dir, true)
			if kind != "destination" {
				if !errors.Is(err, fs.ErrPermission) || !maps.Equal(before, filesIn(t, dir)) {
					t.Fatal("an unsuccessful repair must keep the earlier copy:", err)
				}
				if err := os.Chmod(blocked, reset); err != nil {
					t.Fatal(err)
				}
				got, err = s.Backup(bg, dir, true)
			}
			if err != nil || got.Copied != 1 || got.Bytes != int64(len(data)) {
				t.Fatal("did not repair the checked block:", got, err)
			}
			if saved, err := os.ReadFile(dest); err != nil || !bytes.Equal(saved, data) {
				t.Fatal("the repaired block must match the verified source:", err)
			}
		})
	}
}

func TestBackupPreservesDirectoryAtBlockPath(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	content := send(t, d, noise(100<<10))
	save(t, d, "large", 0, content)
	dir := t.TempDir()
	if _, err := s.Backup(bg, dir, false); err != nil {
		t.Fatal(err)
	}
	dest := (&Disk{dir: filepath.Join(dir, "blocks")}).file(content.Blocks[0])
	if err := os.Rename(dest, dest+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, nonempty := range []bool{false, true} {
		if nonempty {
			leaveFile(t, []byte("keep"), dest, "notes")
		}
		before := filesIn(t, dir)
		if _, err := s.Backup(bg, dir, true); err == nil {
			t.Fatal("replaced a directory with a block")
		}
		if info, err := os.Lstat(dest); err != nil || !info.IsDir() || !maps.Equal(before, filesIn(t, dir)) {
			t.Fatal("did not preserve the directory and its contents:", err)
		}
	}
}

func TestBackupCheckedBlockReadError(t *testing.T) {
	data := bytes.Repeat([]byte("a"), api.MaxInline+1)
	old := bytes.Repeat([]byte("b"), len(data))
	newer := bytes.Repeat([]byte("c"), len(data))
	hash := api.HashBlock(data)
	sourceErr := errors.New("source unavailable")
	for _, tc := range []struct {
		name         string
		source, want []byte
		copied       int64
		cause        error
	}{
		{"repair", data, data, 1, nil},
		{"source read", data, old, 0, sourceErr},
		{"damaged source", newer, old, 0, nil},
		{"destination changed", data, newer, 0, nil},
		{"replacement failed", data, old, 0, fs.ErrNotExist},
	} {
		t.Run(tc.name, func(t *testing.T) {
			from := &Disk{dir: t.TempDir()}
			leaveFile(t, tc.source, from.file(hash))
			disk, err := NewDisk(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dest := disk.file(hash)
			leaveFile(t, old, dest)
			before, err := lstat(dest)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "replacement failed" {
				tmp := filepath.Join(disk.dir, "tmp")
				if err := os.Rename(tmp, tmp+".saved"); err != nil {
					t.Fatal(err)
				}
			}
			readErr := &fs.PathError{Op: "read", Path: dest, Err: syscall.EIO}
			checked := false
			source := &brokenBlobs{Blobs: from, stop: func(int64) error {
				if !checked {
					t.Fatal("read source before checking the destination")
				}
				switch tc.name {
				case "source read":
					return sourceErr
				case "destination changed":
					// Replace the file while keeping its size and modification time.
					if err := os.Rename(dest, dest+".saved"); err != nil {
						t.Fatal(err)
					}
					leaveFile(t, newer, dest)
					if err := os.Chtimes(dest, before.ModTime(), before.ModTime()); err != nil {
						t.Fatal(err)
					}
				}
				return nil
			}}
			b := backupBlocks{source: &Store{blobs: source}, dest: disk, check: true, readFile: func(path string) ([]byte, error) {
				if path != dest {
					t.Fatalf("checked %s, want %s", path, dest)
				}
				checked = true
				return nil, readErr
			}}
			err = b.copy(bg, hash, int64(len(data)))
			if source.reads.Load() == 0 {
				t.Fatal("did not attempt repair after the destination read error:", err)
			}
			if tc.copied == 1 {
				if err != nil {
					t.Fatal(err)
				}
				if after, err := os.Stat(dest); err != nil || os.SameFile(before, after) {
					t.Fatal("block was not replaced:", err)
				}
			} else if !errors.Is(err, readErr) || tc.cause != nil && !errors.Is(err, tc.cause) {
				t.Fatalf("lost the destination read error or repair cause %v: %v", tc.cause, err)
			}
			if b.copied.Load() != tc.copied || b.bytes.Load() != tc.copied*int64(len(data)) {
				t.Fatalf("counted %d blocks and %d bytes", b.copied.Load(), b.bytes.Load())
			}
			if got, err := os.ReadFile(dest); err != nil || !bytes.Equal(got, tc.want) {
				t.Fatal("wrong destination contents:", err)
			}
		})
	}
}
