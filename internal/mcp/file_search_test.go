package mcp

import (
	"strings"
	"testing"
)

func TestSearchingOneFileStaysInItAndKeepsTheGlob(t *testing.T) {
	d, a := pair(t)
	put(t, d, "a.md", "hit top\n")
	put(t, d, "other/a.md", "hit\x00elsewhere\n")

	for _, count := range []bool{false, true} {
		args := in{"pattern": "hit", "path": "a.md", "count": count}
		if got := a.ok("grep", args); strings.Contains(got, "Not searched") {
			t.Errorf("%v read about a file in another folder: %s", args, got)
		}
		args["glob"] = "*.txt"
		a.ok("grep", args, "No match")
	}
	a.ok("list", in{"path": "a.md", "glob": "*.txt"}, "No name matches.")
	a.ok("list", in{"path": "a.md", "glob": "*.md"}, "a.md")
}
