package mcp

import (
	"strings"
	"testing"
)

func TestListFolderResumesWithIssuedCursor(t *testing.T) {
	d, a := pair(t)
	put(t, d, "docs/a.md", "first")
	put(t, d, "docs/b.md", "second")
	first := a.ok("list", in{"path": "docs", "limit": 1}, "docs/a.md", "with cursor ")
	_, rest, _ := strings.Cut(first, "with cursor ")
	cursor, _, _ := strings.Cut(rest, ",")
	second := a.ok("list", in{"path": "docs", "limit": 1, "cursor": cursor}, "docs/b.md")
	if strings.Contains(second, "docs/a.md") || strings.Contains(second, "with cursor ") {
		t.Fatalf("unexpected final page: %s", second)
	}
}

func TestListFileRejectsMalformedCursor(t *testing.T) {
	d, a := pair(t)
	put(t, d, "notes.md", "hello")
	for _, glob := range []string{"", "*.txt"} {
		a.refused("list", in{"path": "notes.md", "glob": glob, "cursor": "!"}, "Start again without one.")
	}
}
