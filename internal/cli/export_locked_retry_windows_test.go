package cli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/bonito-labs/drive/internal/api"
)

// A file the drive deleted cannot be read while another program has it locked.
// The next run removes it, unless it was changed here in the meantime.
func TestExportRetriesALockedDeletion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		edit     string // written after the first attempt, if not empty
		sameTime bool   // and the old modification time put back
	}{
		{name: "unchanged"},
		{name: "edited", edit: "mine"},
		{name: "edited, same size and time", edit: "m", sameTime: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.write("gone", "g")
			out := filepath.Join(t.TempDir(), "out")
			file := filepath.Join(out, "gone")
			if status, s := exportInto(t, r, out); status != 0 {
				t.Fatalf("first: %d %+v", status, s)
			}
			if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: "d", Ops: []api.Op{{Kind: api.OpDelete, Path: "gone", Base: r.seq()}}}); err != nil {
				t.Fatal(err)
			}
			held, err := os.OpenFile(file, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			if err := windows.LockFileEx(windows.Handle(held.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, new(windows.Overlapped)); err != nil {
				t.Fatal(err)
			}
			status, s := exportInto(t, r, out)
			if status != ExitFailed || len(s.Failed) != 1 || len(s.Kept) != 0 || s.Removed != 0 {
				t.Fatalf("locked: %d %+v", status, s)
			}
			if tc.edit != "" {
				before, err := held.Stat()
				if err != nil {
					t.Fatal(err)
				}
				// The program that holds the lock saves.
				if _, err := held.WriteAt([]byte(tc.edit), 0); err != nil {
					t.Fatal(err)
				}
				if err := held.Close(); err != nil {
					t.Fatal(err)
				}
				if tc.sameTime {
					if err := os.Chtimes(file, before.ModTime(), before.ModTime()); err != nil {
						t.Fatal(err)
					}
				}
			} else if err := held.Close(); err != nil {
				t.Fatal(err)
			}

			status, s = exportInto(t, r, out)
			if tc.edit == "" {
				if _, err := os.Lstat(file); status != 0 || s.Removed != 1 || len(s.Kept) != 0 || len(s.Failed) != 0 || !os.IsNotExist(err) {
					t.Fatalf("let go: %d %+v %v", status, s, err)
				}
				return
			}
			if status != ExitFailed || !slices.Equal(s.Kept, []string{"gone"}) || len(s.Failed) != 0 || s.Removed != 0 {
				t.Fatalf("let go: %d %+v", status, s)
			}
			holds(t, out, "gone", tc.edit)
			// Once it has been kept, a later run leaves it alone.
			if status, s = exportInto(t, r, out); status != 0 || s.Removed != 0 {
				t.Errorf("later: %d %+v", status, s)
			}
			holds(t, out, "gone", tc.edit)
		})
	}
}
