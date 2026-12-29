package mcp

import (
	"fmt"
	"testing"
)

func TestRestoreToAnotherPath(t *testing.T) {
	d, a := pair(t)
	first := put(t, d, "a.txt", "one")
	now := put(t, d, "a.txt", "two")
	put(t, d, "taken.txt", "theirs")

	copied := in{"path": "a.txt", "rev": first.Rev, "to": "old/a.txt"}
	a.ok("restore", copied, fmt.Sprintf("Put rev %d of a.txt at old/a.txt.", first.Rev))
	want(t, content(t, d, "old/a.txt"), "one")
	want(t, content(t, d, "a.txt"), "two")
	if e, err := d.Stat(t.Context(), "a.txt"); err != nil || e.ID != now.ID || e.Rev != now.Rev {
		t.Fatalf("the file itself changed: %+v %v", e, err)
	}

	a.ok("restore", in{"path": "a.txt", "rev": first.Rev, "to": "taken.txt"}, "Nothing was restored", "taken.txt: Something else is there")
	want(t, content(t, d, "taken.txt"), "theirs")
	a.refused("restore", in{"path": "a.txt", "to": "b.txt"}, "give its rev")

	a.ok("delete", in{"paths": []string{"a.txt"}})
	a.ok("restore", in{"path": "a.txt", "to": "b.txt"}, "Put a.txt at b.txt.")
	want(t, content(t, d, "b.txt"), "two")
	want(t, content(t, d, "a.txt"), "(not_found)")
}
