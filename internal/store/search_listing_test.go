package store

import (
	"context"
	"errors"
	"iter"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/search"
)

func listingFiles(t *testing.T, seq iter.Seq2[search.File, error]) []search.File {
	t.Helper()
	var files []search.File
	for f, err := range seq {
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	return files
}

func TestSearchListingLivePaths(t *testing.T) {
	ctx := t.Context()
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	must(t, commitOps(d, note("public/team/é.txt"), note("public/z"), note("public.txt"), note("private/b"), note("old/deep/f")))
	id := d.(*Drive).id
	bot := narrowed(t, s, a, id, "public", api.AgentToken)
	move(t, d, "public", "shared")
	apply(t, d, note("public/new"))
	old, err := d.Stat(ctx, "old")
	if err != nil {
		t.Fatal(err)
	}
	info, err := d.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gone := apply(t, d, api.Op{Kind: api.OpDelete, ID: old.ID, Base: info.Seq})
	limited, err := bot.Open(ctx, id)
	if err != nil {
		t.Fatal(err)
	}

	check := func(d api.Drive, folder, from string) {
		t.Helper()
		got := listingFiles(t, (source{d.(*Drive)}).Files(ctx, folder, from))
		want := listingFiles(t, search.Over(d).Files(ctx, folder, from))
		if !slices.Equal(got, want) {
			t.Fatalf("folder %q from %q: got %+v, want %+v", folder, from, got, want)
		}
	}

	// Build the shared table from the narrow caller first. The scope follows
	// the original folder, never its replacement at the old name.
	check(limited, "", "")
	check(d, "", "")
	check(d, "shared", "shared/team/é.txt")
	check(d, "", "public.txt")
	if _, _, err := (source{limited.(*Drive)}).listing(ctx, "private"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("outside grant: %v", err)
	}
	page, err := limited.(*Drive).Grep(ctx, api.GrepOptions{Pattern: "x"})
	if err != nil || !page.Complete || len(page.Matches) != 2 || page.Matches[0].Path != "shared/team/é.txt" || page.Matches[1].Path != "shared/z" {
		t.Fatalf("scoped grep: %+v, %v", page, err)
	}
	apply(t, d, api.Op{Kind: api.OpRestore, ID: gone.ID, Base: gone.Rev})
	check(d, "", "")
	check(limited, "", "")

	_, draft := drafted(t, a, d, "edit")
	apply(t, draft, note("only-in-draft"))
	check(draft, "", "")
	check(d, "", "")
}

type movedAfterInfo struct {
	searchDrive
	move func()
}

func (d movedAfterInfo) Info(ctx context.Context) (api.DriveInfo, error) {
	info, err := d.Drive.Info(ctx)
	d.move()
	return info, err
}

func TestSearchListingExactSnapshot(t *testing.T) {
	ctx := t.Context()
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	apply(t, d, note("before/work/file"))
	whole := searchDrive{&Drive{s: s, n: d.(*Drive).n, id: d.(*Drive).id}}
	earlier := listingFiles(t, search.Over(d).Files(ctx, "", ""))
	changed := movedAfterInfo{whole, func() { move(t, d, "before", "after") }}
	l, err := s.index.Listing(ctx, "moving", changed)
	if err != nil {
		t.Fatal(err)
	}
	if got := listingFiles(t, l.In("", "")); !slices.Equal(got, earlier) {
		t.Fatalf("at %d: got %+v, want %+v", l.Seq, got, earlier)
	}
	next, err := s.index.Listing(ctx, "moving", whole)
	if err != nil {
		t.Fatal(err)
	}
	current := listingFiles(t, search.Over(d).Files(ctx, "", ""))
	if got := listingFiles(t, next.In("", "")); next.Seq <= l.Seq || !slices.Equal(got, current) {
		t.Fatalf("at %d: got %+v, want %+v", next.Seq, got, current)
	}
}

type stopListing struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (c *stopListing) Err() error {
	c.checks++
	if c.checks == 3 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestSearchListingInterrupted(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	must(t, commitOps(d, note("a"), note("b"), note("c"), note("d")))
	whole := searchDrive{&Drive{s: s, n: d.(*Drive).n, id: d.(*Drive).id}}
	info, err := d.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if files, ok, err := whole.SearchFiles(&stopListing{Context: ctx, cancel: cancel}, info.Seq); !errors.Is(err, context.Canceled) || ok || files != nil {
		t.Fatalf("interrupted: got %+v, %v, %v", files, ok, err)
	}
	if files, ok, err := whole.SearchFiles(t.Context(), info.Seq); err != nil || !ok || len(files) != 4 {
		t.Fatalf("retry: got %+v, %v, %v", files, ok, err)
	}
}
