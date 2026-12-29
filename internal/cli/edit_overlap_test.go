package cli

import (
	"strings"
	"testing"
)

func TestEditOverlappingMatches(t *testing.T) {
	r := newRig(t)
	const text = "order\nquantity: 1400\nquantity: 1400\n"
	before := r.write("order.txt", text)
	args := []string{"edit", "order.txt", "--old", "\nquantity: 1400\n", "--new", "\nquantity: 400\n"}
	status, out, note := r.cli("", args...)
	after, err := r.seed.Stat(t.Context(), "order.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.read("order.txt"); status != 1 || out != "" || !strings.Contains(note, "occurs 2 times (lines 1, 2)") || after.Rev != before.Rev || got != text {
		t.Fatalf("status %d, stdout %q, stderr %q, rev %d -> %d, file %q", status, out, note, before.Rev, after.Rev, got)
	}

	// --all keeps its left-to-right, non-overlapping replacements.
	r.expect(0, "order.txt rev 2\n", "", append(args, "--all")...)
	if got := r.read("order.txt"); got != "order\nquantity: 400\nquantity: 1400\n" {
		t.Fatalf("after --all: %q", got)
	}
}
