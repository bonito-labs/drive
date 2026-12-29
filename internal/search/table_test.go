package search_test

import (
	"context"
	"fmt"
	"iter"
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/search"
)

func listed(t *testing.T, all iter.Seq2[search.File, error]) []search.File {
	t.Helper()
	var list []search.File
	for f, err := range all {
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, f)
	}
	return list
}

// The table must always equal a fresh listing, whatever was done to the drive.
func TestListingFollowsTheDrive(t *testing.T) {
	replayed := 0
	for seed := range uint64(either(6, 60)) {
		r := rand.New(rand.NewPCG(seed, 9))
		d := &counted{Drive: apitest.NewMem("test").Open(ada)}
		x := openSmall(t, t.TempDir(), search.Limits{Docs: 100, Text: 1 << 20, Segments: 4, Idle: 100, WarmFiles: 1 << 20, WarmBytes: 1 << 40, Rows: 1 + r.IntN(6)})
		place := func() string {
			return []string{"a", "b", "a.x", "c"}[r.IntN(4)] + []string{"", "/a", "/b", "/b/c", "/d"}[r.IntN(5)]
		}
		for step := range 120 {
			info, _ := d.Info(t.Context())
			op := api.Op{Path: place(), Content: &api.Content{Size: 1, Inline: []byte{byte('a' + r.IntN(9))}}}
			e, err := d.Stat(t.Context(), op.Path)
			if err == nil {
				op.ID, op.Base = e.ID, e.Rev
			}
			switch r.IntN(6) {
			case 0, 1, 2:
				op.Kind = api.OpPut
				if r.IntN(2) == 0 {
					op.Path, op.ID, op.Base = op.Path+fmt.Sprintf("/f%d", r.IntN(5)), "", 0
				}
			case 3:
				op.Kind, op.To, op.Content = api.OpMove, place(), nil
			case 4:
				op.Kind, op.Content = api.OpDelete, nil
				if e.Kind == api.Folder {
					op.Base = info.Seq
				}
			case 5:
				gone, _ := d.List(t.Context(), api.ListOptions{Deleted: true})
				if len(gone.Entries) == 0 {
					continue
				}
				g := gone.Entries[r.IntN(len(gone.Entries))]
				op = api.Op{Kind: api.OpRestore, ID: g.ID, Base: g.Rev}
			}
			_, _ = d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
			if r.IntN(3) > 0 {
				continue
			}
			d.lists = 0
			l, err := x.Listing(t.Context(), "drive", d)
			if err != nil {
				t.Fatal(err)
			}
			if d.lists == 0 {
				replayed++
			}
			for _, folder := range []string{"", "a", "a/b", "missing"} {
				from := []string{"", "a/b", "b", "a.x/f1"}[r.IntN(4)]
				got := listed(t, l.In(folder, from))
				var want []search.File
				if e, err := d.Stat(t.Context(), folder); err == nil && e.Kind == api.Folder || folder == "" {
					want = listed(t, search.Over(d).Files(t.Context(), folder, from))
				}
				if len(got)+len(want) > 0 && !reflect.DeepEqual(got, want) {
					t.Fatalf("seed %d step %d folder %q from %q:\n got %+v\nwant %+v", seed, step, folder, from, got, want)
				}
			}
		}
	}
	if replayed < 100 {
		t.Fatalf("only %d listings came from the change feed", replayed)
	}
}

type counted struct {
	api.Drive
	lists int
}

func (c *counted) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	c.lists++
	return c.Drive.List(ctx, opt)
}

type hooked struct {
	api.Drive
	before func()
}

func (h *hooked) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	if h.before != nil {
		h.before()
		h.before = nil
	}
	return h.Drive.List(ctx, opt)
}

func TestListingWhileFoldersMove(t *testing.T) {
	d := apitest.NewMem("test").Open(ada)
	put(t, d, "a/one", "1")
	put(t, d, "c/two", "2")
	move := func(from, to string) {
		e, err := d.Stat(t.Context(), from)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to}}}); err != nil {
			t.Fatal(err)
		}
	}
	x := openSmall(t, t.TempDir(), search.Limits{Docs: 100, Text: 1 << 20, Segments: 4, Idle: 100, WarmFiles: 1000, WarmBytes: 1 << 20})
	busy := &hooked{Drive: d, before: func() {
		move("a", "b")
		move("c", "a")
	}}
	for range 2 {
		if _, err := x.Listing(t.Context(), "drive", busy); err != nil {
			t.Fatal(err)
		}
	}
	l, _ := x.Listing(t.Context(), "drive", busy)
	if got, want := listed(t, l.In("", "")), listed(t, search.Over(d).Files(t.Context(), "", "")); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
