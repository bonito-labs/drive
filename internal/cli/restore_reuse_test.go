package cli

import (
	"regexp"
	"strings"
	"testing"
)

func TestRestoreNamesWhatWasDeletedThere(t *testing.T) {
	r := newRig(t)
	r.write("a/p", "old")
	r.expect(0, "", "Deleted", "rm", "a/p")
	r.write("a/p", "later")
	r.expect(0, "", "Deleted the folder a with 1 file.", "rm", "-r", "a")
	r.write("a/q", "q")
	status, out, errOut := r.cli("", "restore", "a/p")
	listed := regexp.MustCompile(`(ent_\S+) \((\d) bytes, `).FindAllStringSubmatch(errOut, -1)
	if status != ExitNotFound || out != "" || strings.Count(errOut, "\n") != 1 || len(listed) != 2 || listed[0][2] != "5" || listed[1][2] != "3" {
		t.Fatalf("status %d\n%s%s", status, out, errOut)
	}
	r.expect(0, "restored  a/p  It comes back from the trash.\n", "", "restore", "--id", listed[0][1], "a/p", "--dry-run")
	if status, _, errOut := r.cli("", "restore", "--id", listed[1][1], "--to", "b", "a/p"); status != 0 {
		t.Fatal(errOut)
	}
	r.expect(0, "old", "", "cat", "b")
	r.expect(ExitUsage, "", "--id or --at", "restore", "--id", listed[0][1], "--at", "1", "a/p")
}
