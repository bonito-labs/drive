package search_test

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/search"
)

func TestRankedPhraseCountPastLimit(t *testing.T) {
	for _, tc := range []struct {
		text  string
		total int
	}{
		{"billing needs review", 1},
		{"billing review", 2},
	} {
		t.Run(tc.text, func(t *testing.T) {
			_, src := drive(t, "billing review.md", "agenda", "notes.md", tc.text)
			x := openSmall(t, t.TempDir(), search.Limits{})
			addAll(t, x, src)
			page := ranked(t, x, src, api.SearchOptions{Query: `"billing review"`, Limit: 1})
			if !page.Complete || page.More || page.Total != tc.total || len(page.Hits) != 1 || page.Hits[0].Path != "billing review.md" {
				t.Errorf("got %+v, want only billing review.md shown and exactly %d matches", page, tc.total)
			}
		})
	}
}
