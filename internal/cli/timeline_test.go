package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

// Two file versions can have the same local clock reading an hour apart.
// File details and diff headers should distinguish them just as history does.
func TestFileTimesInRepeatedMinute(t *testing.T) {
	if !inZone(t, "America/Chicago") {
		return
	}
	r := newRig(t)
	const first = "2026-11-01T01:30:15.1234567-05:00"
	const second = "2026-11-01T01:30:15.1234567-06:00"
	saveAt(t, r, "a.txt", "old\n", first)
	saveAt(t, r, "b.txt", "other\n", first)
	saveAt(t, r, "a.txt", "new\n", second)
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"ls", "-l"}, []string{first, second}},
		{[]string{"stat", "b.txt"}, []string{first}},
		{[]string{"stat", "a.txt"}, []string{second}},
		{[]string{"diff", "a.txt"}, []string{first, second}},
		{[]string{"history", "a.txt"}, []string{first, second}},
		{[]string{"stat", "--json", "a.txt"}, []string{"2026-11-01T07:30:15.1234567Z"}},
	} {
		status, out, errOut := r.cli("", tc.args...)
		for _, want := range tc.want {
			if status != 0 || !strings.Contains(out, want) {
				t.Errorf("%v: missing %s, exit %d, stdout %q, stderr %q", tc.args, want, status, out, errOut)
			}
		}
	}
	// b.txt was last written in the first hour and deleted in the second.
	r.expect(0, "", "Deleted b.txt.", "rm", "b.txt")
	if status, out, errOut := r.cli("", "trash"); status != 0 || !strings.Contains(out, second) {
		t.Errorf("trash: missing %s, exit %d, stdout %q, stderr %q", second, status, out, errOut)
	}
}

// Rounding the rejected time to a minute would suggest a cutoff that
// does contain the first save when passed back to export.
func TestExportBeforeFirstSaveWithinMinute(t *testing.T) {
	if !inZone(t, "America/Chicago") {
		return
	}
	r := newRig(t)
	saveAt(t, r, "a.txt", "first\n", "2026-03-08T01:59:59.9999999-06:00")
	const before = "2026-03-08T01:59:59.999999899-06:00"
	out := filepath.Join(t.TempDir(), "out")
	r.expect(ExitFailed, "", "Nothing was on the drive yet at "+before+".", "export", "--at", before, out, "x:")
	if status, _, errOut := r.cli("", "export", "--at", "2026-03-08 01:59", out, "x:"); status != 0 {
		t.Fatalf("end of the minute: exit %d, stderr %q", status, errOut)
	}
}
