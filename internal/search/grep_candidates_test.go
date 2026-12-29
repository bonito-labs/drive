package search_test

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/search"
)

func TestGrepAllocatesJobsOnlyForCandidates(t *testing.T) {
	const n = 4096
	src := numbered(n)
	x := openSmall(t, t.TempDir(), search.Limits{Docs: n + 1, Text: 1 << 20})
	addAll(t, x, src)
	x.Wait()
	// Leave room for query compilation and workers, but not a job for every file.
	allocs := testing.AllocsPerRun(3, func() {
		page, err := x.Grep(t.Context(), src, api.GrepOptions{Pattern: "unique04095mark"})
		if err != nil || !page.Complete || len(page.Matches) != 1 || page.Matches[0].Path != "f04095" {
			t.Fatalf("got %d matches, complete %v, error %v", len(page.Matches), page.Complete, err)
		}
	})
	if allocs > n/2 {
		t.Fatalf("%.0f allocations for one candidate in %d files", allocs, n)
	}
}
