package search_test

import (
	"slices"
	"testing"
)

func TestRankPastedFileNamesAndPaths(t *testing.T) {
	const archived, source = "archive/src/Cafe.ts", "src/Café.ts"
	_, src := drive(t, archived, "export default 0", source, "export default 0")
	find := both(t, src)
	for _, query := range []string{"src/Café.ts", "src/Cafe\u0301.ts", `src\Café.ts`, "Café.ts", "Cafe\u0301.ts", "Cafe\u0301"} {
		if got := paths(find(query)); !slices.Equal(got, []string{source, archived}) {
			t.Errorf("%q: got %v, want the exact file first and both hits retained", query, got)
		}
	}
	if got := paths(find("Cafe.ts")); !slices.Equal(got, []string{archived, source}) {
		t.Errorf("unaccented name: got %v", got)
	}
}
