package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/search"
)

func TestSearchSmallFolderBeforeRoot(t *testing.T) {
	s, owner, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	must(t, commitOps(d, note("team/sub/a"), note("team/sub/a.txt"), note("team/sub/b-1"), note("team/sub/b/file"), note("team/sub/γ/b"), note("team/sub.txt"), note("elsewhere")))
	ctx := t.Context()
	id := d.(*Drive).id
	scoped, err := narrowed(t, s, owner, id, "team/sub", api.AgentToken).Open(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	check := func(d api.Drive, folder, from string) {
		t.Helper()
		got := listingFiles(t, (source{d.(*Drive)}).Files(ctx, folder, from))
		want := listingFiles(t, search.Over(d).Files(ctx, folder, from))
		if !slices.Equal(got, want) {
			t.Fatalf("folder %q from %q: got %+v want %+v", folder, from, got, want)
		}
	}
	check(d, "team/sub", "")
	check(scoped, "", "")
	check(scoped, "team", "team/sub/a.txt")
	check(scoped, "team/sub/γ", "")
	move(t, d, "team/sub", "team/live")
	apply(t, d, note("team/sub/new"))
	check(scoped, "", "")
	if _, err := scoped.(*Drive).Grep(ctx, api.GrepOptions{Folder: "team/sub", Pattern: "x"}); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("replacement at old name: %v", err)
	}

	if s.index.TracksListing((source{d.(*Drive)}).listingKey()) {
		t.Fatal("small folder loaded the whole drive")
	}
	check(d, "", "")
	check(scoped, "", "")
}

func TestSearchFolderLimitAndCancellation(t *testing.T) {
	ctx := t.Context()
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	var ops []api.Op
	for i := 0; i < smallSearchEntries; i++ {
		ops = append(ops, note(fmt.Sprintf("folder/%03d", i)))
	}
	must(t, commitOps(d, ops...))
	src := source{d.(*Drive)}
	interrupted, cancel := context.WithCancel(ctx)
	defer cancel()
	var failed bool
	for f, err := range src.Files(&stopListing{Context: interrupted, cancel: cancel}, "folder", "") {
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("partial result %+v, %v", f, err)
		}
		failed = true
	}
	if !failed {
		t.Fatal("lost cancellation")
	}
	check := func() {
		t.Helper()
		got := listingFiles(t, src.Files(ctx, "folder", ""))
		want := listingFiles(t, search.Over(d).Files(ctx, "folder", ""))
		if !slices.Equal(got, want) {
			t.Fatalf("folder listing differs, got %d files want %d", len(got), len(want))
		}
	}
	check()
	if s.index.TracksListing(src.listingKey()) {
		t.Fatal("loaded whole table at the limit")
	}
	apply(t, d, note("folder/sub/z"))
	check()
	if !s.index.TracksListing(src.listingKey()) {
		t.Fatal("larger folder did not fall back to the shared table")
	}
}
