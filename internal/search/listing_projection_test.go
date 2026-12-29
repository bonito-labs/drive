package search_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/search"
)

type projection struct {
	*counted
	files []search.File
	seq   int64
	err   error
}

func (d *projection) SearchFiles(ctx context.Context, seq int64) ([]search.File, bool, error) {
	return slices.Clone(d.files), seq == d.seq, d.err
}

func TestListingProjection(t *testing.T) {
	ctx := t.Context()
	d := apitest.NewMem("test").Open(ada)
	put(t, d, "a", "alpha")
	b := put(t, d, "b", "beta")
	want := listed(t, search.Over(d).Files(ctx, "", ""))
	x := openSmall(t, t.TempDir(), search.Limits{})

	// A failed read cannot install a partial listing or silently switch paths.
	p := &projection{counted: &counted{Drive: d}, seq: b.Rev, files: want[:1], err: context.Canceled}
	if _, err := x.Listing(ctx, "drive", p); !errors.Is(err, context.Canceled) || p.lists != 0 {
		t.Fatalf("failed projection: err %v, full lists %d", err, p.lists)
	}
	p.files = []search.File{want[1], want[0]}
	p.err = nil
	l, err := x.Listing(ctx, "drive", p)
	if err != nil {
		t.Fatal(err)
	}
	if got := listed(t, l.In("", "")); !slices.Equal(got, want) || p.lists != 0 {
		t.Fatalf("retry: got %+v, full lists %d", got, p.lists)
	}

	// A source can decline when it no longer has the requested snapshot.
	p.seq++
	p.files = want[:1]
	l, err = x.Listing(ctx, "another", p)
	if err != nil {
		t.Fatal(err)
	}
	if got := listed(t, l.In("", "")); !slices.Equal(got, want) || p.lists == 0 {
		t.Fatalf("fallback: got %+v, full lists %d", got, p.lists)
	}
}
