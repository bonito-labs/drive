package search_test

import (
	"slices"
	"testing"
)

func TestJoinedFileStemCountedOnce(t *testing.T) {
	_, src := drive(t, "UserProfile.s", "same", "UserProfile.go", "same")
	hits := both(t, src)("userprofile").Hits
	if len(hits) != 2 || hits[0].Score != hits[1].Score {
		t.Fatalf("equivalent joined names scored differently: %+v", hits)
	}
}

func TestRankJoinedFileStem(t *testing.T) {
	_, src := drive(t,
		"src/UserProfile.tsx", "export default 0",
		"guide.md", "UserProfile UserProfile UserProfile",
	)
	find := both(t, src)
	for _, query := range []string{"userprofile", "USERPROFILE", "src/userprofile"} {
		if got := paths(find(query)); !slices.Equal(got, []string{"src/UserProfile.tsx", "guide.md"}) {
			t.Errorf("%q: got %v, want the matching file before the guide", query, got)
		}
	}
}
