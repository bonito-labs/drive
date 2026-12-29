package mcp

import (
	"strings"
	"testing"
)

func TestEditOverlappingMatches(t *testing.T) {
	d, a := pair(t)
	put(t, d, "order.txt", "order\nquantity: 1400\n")
	a.ok("read", in{"path": "order.txt"}, "rev 1")
	const text = "order\nquantity: 1400\nquantity: 1400\n"
	before := put(t, d, "order.txt", text)
	edit := in{"path": "order.txt", "old_text": "\nquantity: 1400\n", "new_text": "\nquantity: 400\n"}
	msg, saved := a.call("edit", edit)
	after, err := d.Stat(t.Context(), "order.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got := content(t, d, "order.txt"); saved || !strings.Contains(msg, "now there 2 times") || after.Rev != before.Rev || got != text {
		t.Fatalf("saved %v, reply %q, rev %d -> %d, file %q", saved, msg, before.Rev, after.Rev, got)
	}
	a.refused("edit", edit, "occurs 2 times (lines 1, 2)")
	edit["replace_all"] = true
	a.ok("edit", edit, "Edited order.txt, rev 3")
	want(t, content(t, d, "order.txt"), "order\nquantity: 400\nquantity: 1400\n")
}
