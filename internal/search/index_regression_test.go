package search_test

import (
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/search"
)

func TestLookupAcrossSegmentReplacement(t *testing.T) {
	x := openSmall(t, t.TempDir(), search.Limits{Segments: 1, Idle: 100})
	src := newFiles("still in use")
	addAll(t, x, src)
	x.Elapse(80 * time.Second)
	filter, err := x.May("absent", false)
	if err != nil {
		t.Fatal(err)
	}
	addAll(t, x, newFiles("second"))
	x.Wait()
	// This filter still reads the original segment after compaction.
	filter(src.list[0])
	x.Elapse(80 * time.Second)
	addAll(t, x, newFiles("third"))
	x.Wait()
	if s := x.Stats(); s.Docs != 3 || s.Segments != 1 || s.LastError != nil {
		t.Fatalf("lookup lost during segment replacement: %+v", s)
	}
}

func TestOlderFilterDoesNotExpireRecentLookup(t *testing.T) {
	x := openSmall(t, t.TempDir(), search.Limits{Segments: 1, Idle: 100})
	src := newFiles("still in use")
	addAll(t, x, src)
	older, err := x.May("absent", false)
	if err != nil {
		t.Fatal(err)
	}

	// A slow search reaches the file after a newer search has looked it up.
	x.Elapse(time.Hour)
	found(t, x, src, "still")
	older(src.list[0])
	addAll(t, x, newFiles("force a merge"))
	x.Wait()
	if s := x.Stats(); s.Docs != 2 || s.Segments != 1 || s.LastError != nil {
		t.Fatalf("after merging with a recently searched file: %+v", s)
	}
}
