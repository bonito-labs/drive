package store

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestRecursiveConflictGlob(t *testing.T) {
	t.Parallel()
	a, d := person(t, fresh(t))
	many(t, d, "team/old", 66)
	original := putFile(t, d, "team/old/report.md", "first", 0)
	r, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpPut, Path: original.Path, Content: text("second"), OnConflict: api.Copy},
		put("team/a (conflict resolution).md", text("lookalike")),
		put("team/a.txt", text("between")),
		put("team/z (conflict folder)/note", text("ordinary")),
		put("private/note (conflict other).md", text("outside")),
	}})
	must(t, err)
	conflict := r.Results[0].Copy
	if conflict == nil || conflict.CopyOf != original.ID {
		t.Fatal("expected a conflict copy")
	}
	_, reader := agent(t, a, d, "team", 0)
	move(t, d, original.Path, "private/report.md")
	move(t, d, "team/old", "team/a")

	for _, view := range []api.Drive{d, reader} {
		count := 4
		if view == reader {
			count = 3
		}
		all, err := view.List(bg, api.ListOptions{Recursive: true})
		must(t, err)
		opt := api.ListOptions{Recursive: true, Glob: "* (conflict *", Limit: 1}
		var matches []int
		for i, e := range all.Entries {
			if strings.Contains(e.Name, " (conflict ") {
				matches = append(matches, i)
			}
		}
		if all.Cursor != "" || len(matches) != count {
			t.Fatalf("unexpected reference listing: %d matches, cursor %q", len(matches), all.Cursor)
		}
		for i, at := range matches {
			want := all.Entries[at]
			cursor := ""
			if i+1 < len(matches) {
				cursor = all.Entries[matches[i+1]-1].Path
			}
			page, err := view.List(bg, opt)
			must(t, err)
			if len(page.Entries) != 1 || page.Entries[0] != want || page.Cursor != cursor {
				t.Fatalf("after %q got %+v, want %+v and cursor %q", opt.Cursor, page, want, cursor)
			}
			if want.ID == conflict.ID && (want.Path != "team/a/"+conflict.Name || (want.CopyOf == "") != (view == reader)) {
				t.Fatalf("wrong path or original after move: %+v", want)
			}
			opt.Cursor = page.Cursor
		}
	}
}
