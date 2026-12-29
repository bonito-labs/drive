package mcp

import (
	"fmt"
	"strings"
	"testing"
)

func TestStaleDoesNotHideMissingOrFilteredInputs(t *testing.T) {
	d, a := pair(t)
	a.ok("write", in{"path": "first/notes", "content": "notes"})
	a.ok("history", in{"path": "first", "stale": true}, "No recorded inputs")
	for i := range 21 {
		p := fmt.Sprintf("in/%d.csv", i)
		put(t, d, p, "one")
		a.ok("read", in{"path": p})
	}
	a.ok("write", in{"path": "out/report", "content": "one"})
	put(t, d, "in/0.csv", "two")
	args := in{"path": "out", "stale": true}
	got := a.ok("history", args, "Left out 1 changed input", "bonito stale --all")
	if strings.Contains(got, "No file here") || strings.Contains(got, "out/report") {
		t.Fatal(got)
	}
	a.ok("write", in{"path": "out/named", "content": "one per 0.csv"})
	a.ok("history", args, "out/named", "Left out 1 changed input")
}
