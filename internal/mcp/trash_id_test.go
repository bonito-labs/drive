package mcp

import (
	"fmt"
	"strings"
	"testing"
)

// The path and deleter alone do not distinguish two deleted entries. A
// revision of either one is also unusable on the live replacement.
func TestRestoreIDFromTrash(t *testing.T) {
	d, a := pair(t)
	const p = "menu.txt"
	first := put(t, d, p, "approved")
	a.ok("delete", in{"paths": []string{p}})
	second := put(t, d, p, "tentative")
	a.ok("delete", in{"paths": []string{p}})
	live := put(t, d, p, "current")
	fresh := connect(t, d)
	listing := fresh.ok("list", in{"deleted": true})
	rows := strings.Split(listing, "\n")
	if len(rows) != 2 {
		t.Fatalf("trash: %q", listing)
	}
	for seq, id := range map[int64]string{first.Rev + 1: first.ID, second.Rev + 1: second.ID} {
		matches := func(row string) bool {
			return strings.Contains(row, fmt.Sprintf("in seq %d, ", seq)) && strings.HasSuffix(row, ". Restore ID "+id+".")
		}
		if !matches(rows[0]) && !matches(rows[1]) {
			t.Fatalf("trash did not associate the deletion with its restore id: %s", listing)
		}
	}
	fresh.refused("restore", in{"path": p, "to": "copy.txt"}, "give its rev", "deleted=true", "id")
	fresh.refused("restore", in{"path": p, "to": "copy.txt", "rev": first.Rev}, "no version")
	want(t, content(t, d, "copy.txt"), "(not_found)")
	fresh.ok("restore", in{"path": p, "to": "copy.txt", "id": first.ID}, "Put menu.txt at copy.txt.")
	want(t, content(t, d, "copy.txt"), "approved")
	want(t, content(t, d, p), "current")
	now, err := d.Stat(t.Context(), p)
	if err != nil || now.ID != live.ID || now.Rev != live.Rev {
		t.Fatalf("live file changed: %+v %v", now, err)
	}
}
