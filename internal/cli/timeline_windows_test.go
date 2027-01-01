package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Applications can save different bytes at the same two-second timestamp,
// or leave the bytes alone and change only the last FILETIME tick.
func TestWindowsTimelineReimport(t *testing.T) {
	if !inZone(t, "America/Chicago") {
		return
	}
	r := newRig(t)
	const first = "2026-11-01T01:30:00-05:00"
	const second = "2026-11-01T01:30:00-06:00"
	saveAt(t, r, "file.txt", "old\r\n", first)
	saveAt(t, r, "file.txt", "new\r\n", second)
	out := t.TempDir()
	file := filepath.Join(out, "file.txt")
	for _, tc := range []struct{ at, want string }{{first, "old\r\n"}, {second, "new\r\n"}} {
		if status, _, errOut := r.cli("", "export", "--at", tc.at, out); status != 0 {
			t.Fatalf("export at %s: %d %s", tc.at, status, errOut)
		}
		holds(t, out, "file.txt", tc.want)
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.ModTime().Local().Format(time.RFC3339Nano); got != tc.at {
			t.Fatalf("mtime %s, want %s", got, tc.at)
		}
	}

	before := r.seq()
	watch := &watchedUpload{Drive: r.drive}
	r.drive = watch
	saved := time.Date(2026, 11, 1, 7, 30, 0, 0, time.UTC)
	if err := os.Chtimes(file, time.Time{}, saved.Add(100*time.Nanosecond)); err != nil {
		t.Fatal(err)
	}
	if status, s := r.imported("--replace", out); status != 0 || s.Same != 1 || s.Sent != 0 || r.seq() != before || watch.requests.Load() != 0 {
		t.Fatalf("touch only: exit %d, %+v, upload requests %d", status, s, watch.requests.Load())
	}
	if err := os.WriteFile(file, []byte("own\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, time.Time{}, saved); err != nil {
		t.Fatal(err)
	}
	if status, s := r.imported("--replace", out); status != 0 || s.Sent != 1 || r.seq() != before+1 || r.read("file.txt") != "own\r\n" {
		t.Fatalf("same size and time: exit %d, %+v", status, s)
	}
	if status, s := r.imported("--replace", out); status != 0 || s.Same != 1 || s.Sent != 0 || r.seq() != before+1 {
		t.Fatalf("repeat: exit %d, %+v", status, s)
	}
}
