package mcp

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestCoalescedEditsCountOnlyFinalInlineContent(t *testing.T) {
	initial := "a"
	b := batch{
		call:   &call{Context: t.Context()},
		files:  map[string]*staged{"note": {entry: api.Entry{Kind: api.File}, text: &initial}},
		inline: maxInline - 2, // other files leave two bytes in this commit
	}
	edit := func(i int, old, next string) error {
		return b.add(i, changeItem{Action: "edit", Path: "note", OldText: old, NewText: &next})
	}
	if err := edit(0, "a", "bb"); err != nil {
		t.Fatal(err)
	}
	if err := edit(1, "bb", "cc"); err != nil {
		t.Fatal(err)
	}
	if len(b.ops) != 1 || string(b.ops[0].Content.Inline) != "cc" || b.inline != maxInline {
		t.Fatalf("got %d ops, %d inline bytes, want one put of cc at the limit", len(b.ops), b.inline)
	}
	if err := edit(2, "cc", "ddd"); err == nil || !strings.Contains(err.Error(), "smaller groups") {
		t.Fatalf("expected inline limit error, got %v", err)
	}
}
