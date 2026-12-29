package search

import (
	"fmt"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestRecentBounds(t *testing.T) {
	var st state
	save := func(pattern string, segments, words int) *recentFilter {
		p, err := compile(api.GrepOptions{Pattern: pattern})
		if err != nil {
			t.Fatal(err)
		}
		f := filter{state: &st, may: make([]bitset, segments)}
		f.may[0] = make(bitset, 1, words-1) // the whole backing array stays live
		f.may[1] = bitset{1}
		f.endPage(p, true)
		return st.recent.get(p.filterKey())
	}
	full := save("full", maxRecentSegments, maxRecentWords)
	if full == nil || save("many", maxRecentSegments+1, 2) != nil || save("large", 2, maxRecentWords+1) != nil {
		t.Fatal("wrong limit on a single filter")
	}
	small := save("small", 2, 2)
	if small == nil || st.recent.get(full.key) != nil {
		t.Fatal("the filters must share the budget")
	}
	for i := range maxRecentFilters {
		save(fmt.Sprintf("pattern%d", i), 2, 2)
	}
	if st.recent.get(small.key) != nil {
		t.Fatal("the oldest filter was not evicted")
	}
}

func TestRecentOverlappingSearches(t *testing.T) {
	p, err := compile(api.GrepOptions{Pattern: "needle"})
	if err != nil {
		t.Fatal(err)
	}
	var st state
	first := &filter{state: &st, may: []bitset{{1}}}
	first.endPage(p, true)
	old := st.recent.get(p.filterKey())
	if old == nil {
		t.Fatal("first page did not save a filter")
	}
	// A second search starts while the first search is on its last page.
	last := &filter{state: &st, recent: old}
	second := &filter{state: &st, may: []bitset{{1}}}
	second.endPage(p, true)
	last.endPage(p, false)
	if got := st.recent.get(p.filterKey()); got == nil || got == old {
		t.Fatal("the first search removed its replacement")
	}
}
