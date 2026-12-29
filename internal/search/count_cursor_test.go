package search_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/search"
)

func TestCountCursorAdvancesPastWholeFile(t *testing.T) {
	// One file alone fills the page of groups.
	var text strings.Builder
	for i := range 10_001 {
		fmt.Fprintln(&text, "needle", i)
	}
	src := newFiles(text.String(), "needle last")
	x := openSmall(t, t.TempDir(), search.Limits{Text: 1 << 20})
	addAll(t, x, src)
	for _, index := range []*search.Index{nil, x} {
		opt := api.GrepOptions{Pattern: "needle (.+)", Count: true}
		first, err := index.Grep(t.Context(), src, opt)
		if err != nil || first.Complete || first.Cursor == "" || len(first.Counts) != 10_001 {
			t.Fatalf("first page: %d groups, complete %v, cursor %q, error %v", len(first.Counts), first.Complete, first.Cursor, err)
		}
		opt.Cursor = first.Cursor
		next := &countingSource{Source: src}
		last, err := index.Grep(t.Context(), next, opt)
		if err != nil || !last.Complete || last.Cursor != "" || !slices.Equal(last.Counts, []api.Count{{Of: "last", Lines: 1}}) || next.reads.Load() != 1 {
			t.Errorf("indexed %v: second page read %d files, got %d groups, complete %v, cursor %q, error %v",
				index != nil, next.reads.Load(), len(last.Counts), last.Complete, last.Cursor, err)
		}
	}
}
