package store

import (
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestWideFolderPages(t *testing.T) {
	t.Parallel()
	a, d := person(t, fresh(t))
	many(t, d, "Docs", 65)
	_, reader := agent(t, a, d, "Docs", 0)
	r, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Session: "review", Ops: []api.Op{
		put("Docs/b.md", text("last")),
		{Kind: api.OpPut, Path: "Docs/Z.md", Content: text("old"), Exec: true},
		put("Docs/B.txt", text("skip")),
		put("Docs/A.md", text("first")),
		put("Docs/sub/hidden.md", text("nested")),
		put("private.md", text("outside")),
	}})
	must(t, err)
	last, old, first := r.Results[0].Entry, r.Results[1].Entry, r.Results[3].Entry
	opt := api.ListOptions{Folder: "Docs", Glob: "*.md", Limit: 1}
	page, err := reader.List(bg, opt)
	must(t, err)
	if !slices.Equal(page.Entries, []api.Entry{first}) || page.Cursor != "Docs/B.txt" {
		t.Fatalf("first page = %+v", page)
	}

	// The cursor names a skipped file. Resuming must work even after it goes away.
	_, draft := drafted(t, a, d, "review")
	must(t, commitOps(d, api.Op{Kind: api.OpDelete, Path: page.Cursor, Base: r.Seq}))
	current := putFile(t, d, old.Path, "changed", old.Rev)
	proposed := putFile(t, draft, old.Path, "draft", old.Rev)
	opt.Cursor, opt.Limit = page.Cursor, 2
	check := func(view api.Drive, seq int64, want api.Entry) {
		t.Helper()
		opt.AsOf = seq
		got, err := view.List(bg, opt)
		must(t, err)
		if !slices.Equal(got.Entries, []api.Entry{want, last}) || got.Cursor != "" {
			t.Fatalf("after %q at %d got %+v, want %+v then %+v", opt.Cursor, seq, got, want, last)
		}
	}
	check(reader, 0, current)
	check(reader, r.Seq, old)
	check(draft, 0, proposed)
}
