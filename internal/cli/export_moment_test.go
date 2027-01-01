package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// export --at picks the same commit as restore --at for the same words.
func TestExportAtReadsAMomentAsRestoreDoes(t *testing.T) {
	if !inZone(t, "America/Los_Angeles") {
		return
	}
	r := newRig(t)
	saveAt(t, r, "d/a.md", "before\n", "2026-10-31T12:00:00-07:00")
	saveAt(t, r, "d/a.md", "first\n", "2026-11-01T01:30:30-07:00")
	saveAt(t, r, "d/a.md", "second\n", "2026-11-01T01:30:30-08:00")
	saveAt(t, r, "d/a.md", "noon\n", "2026-11-01T12:00:30-08:00")
	saveAt(t, r, "d/a.md", "after\n", "2026-11-02T12:00:00-08:00")
	for _, tc := range []struct{ at, want string }{
		{"2026-11-01", "noon\n"},
		{"2026-11-01 12:00", "noon\n"},
		{"2026-11-01T12:00", "noon\n"},
		{"2026-11-01 12:00:00", "second\n"},
		{"2026-11-01T01:30:30-07:00", "first\n"},
		{"2026-11-01T01:30:30-08:00", "second\n"},
	} {
		to := filepath.Join(t.TempDir(), "out")
		status, _, errOut := r.cli("", "export", "--at", tc.at, to, "x/d")
		got, err := os.ReadFile(filepath.Join(to, "a.md"))
		if status != 0 || err != nil || string(got) != tc.want {
			t.Errorf("--at %s: exit %d %q, got %q %v, want %q", tc.at, status, errOut, got, err, tc.want)
		}
	}
	for at, problem := range map[string]string{
		"2026-11-01 01:30":    "twice",
		"2026-11-01 01:30:30": "twice",
		"2026-03-08 02:30":    "skips",
	} {
		to := filepath.Join(t.TempDir(), "out")
		r.expect(ExitUsage, "", problem, "export", "--at", at, to, "x/d")
		if _, err := os.Stat(to); !os.IsNotExist(err) {
			t.Errorf("--at %s: wrote %s: %v", at, to, err)
		}
	}
}

func TestExportGitAtTheEndOfAMinute(t *testing.T) {
	needGit(t)
	if !inZone(t, "America/Los_Angeles") {
		return
	}
	r := newRig(t)
	saveAt(t, r, "a.md", "before\n", "2026-11-01T01:20:00-07:00")
	saveAt(t, r, "a.md", "last\n", "2026-11-01T12:00:59.75-08:00")
	saveAt(t, r, "a.md", "later\n", "2026-11-01T12:01:00-08:00")
	dir := filepath.Join(t.TempDir(), "copy")
	r.expect(ExitUsage, "", "twice", "export", "--git", dir, "--at", "2026-11-01 01:30", "x:")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("ambiguous time left a directory at %s: %v", dir, err)
	}
	if status, _, errOut := r.cli("", "export", "--git", dir, "--at", "2026-11-01 12:00", "x:"); status != 0 {
		t.Fatalf("export: %d %q", status, errOut)
	}
	if got := gitRun(t, dir, "show", "main:a.md"); got != "last\n" {
		t.Fatalf("exported %q", got)
	}
}

func TestExportAtAnExactTimeBeforeTheFirstSave(t *testing.T) {
	if !inZone(t, "America/Los_Angeles") {
		return
	}
	r := newRig(t)
	saveAt(t, r, "a.md", "first\n", "2026-11-01T01:30:00-08:00")
	const when = "2026-11-01T01:30:00-07:00"
	r.expect(ExitFailed, "", "Nothing was on the drive yet at "+when+".", "export", "--at", when, t.TempDir(), "x:")
}
