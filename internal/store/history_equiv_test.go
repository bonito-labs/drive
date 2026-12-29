package store

import (
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestHistoryByIDAcrossCommits(t *testing.T) {
	t.Parallel()
	a, d := person(t, fresh(t))
	original := putFile(t, d, "docs/plan.md", "first", 0)
	_, reader := agent(t, a, d, "docs", 0)
	renamed, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Message: "Rename plan", Ops: []api.Op{
		{Kind: api.OpMove, ID: original.ID, Base: original.Rev, To: "docs/next.md"},
		{Kind: api.OpMove, ID: original.ID, Base: original.Rev, To: "docs/final.md"},
	}})
	must(t, err)
	_, draft := drafted(t, a, d, "review")
	proposed := putFile(t, draft, "docs/final.md", "proposed", renamed.Seq)
	mixed, err := d.Commit(bg, api.CommitRequest{
		Key: api.NewKey(), Message: "Private notes", Session: "editor",
		Past: &api.Past{Author: "Author", Time: time.Unix(123, 0).UTC()},
		Ops: []api.Op{
			{Kind: api.OpPut, ID: original.ID, Base: renamed.Seq, Content: text("published")},
			put("notes.txt", text("private")),
		},
	})
	must(t, err)
	for _, tc := range []struct {
		name string
		view api.Drive
		head api.Entry
	}{
		{"owner", d, mixed.Results[0].Entry},
		{"reader", reader, mixed.Results[0].Entry},
		{"draft", draft, proposed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := api.HistoryOptions{ID: original.ID, Limit: 1}
			read := func(next int64, want ...api.Entry) []api.Change {
				t.Helper()
				p, err := tc.view.History(bg, opt)
				must(t, err)
				if p.Next != next || p.More != (next != 0) || len(p.Changes) != len(want) {
					t.Fatalf("before %d: %+v", opt.Before, p)
				}
				for i, e := range want {
					if p.Changes[i].Entry != e {
						t.Fatalf("got %+v, want %+v", p.Changes[i].Entry, e)
					}
				}
				opt.Before = p.Next
				return p.Changes
			}
			head := read(tc.head.Rev, tc.head)[0]
			if tc.view == reader && (head.Message != "" || head.Past != nil) {
				t.Fatalf("partially visible commit disclosed metadata: %+v", head)
			}
			if tc.view == d && (head.Message != "Private notes" || head.Past == nil) {
				t.Fatalf("owner lost metadata: %+v", head)
			}
			moves := read(renamed.Seq, renamed.Results[1].Entry, renamed.Results[0].Entry)
			if moves[0].From != "docs/next.md" || moves[1].From != original.Path || moves[0].Message != "Rename plan" {
				t.Fatalf("rename history: %+v", moves)
			}
			read(0, original)
		})
	}
}

func TestHistoryByIDCrossesGrant(t *testing.T) {
	t.Parallel()
	a, d := person(t, fresh(t))
	start := putFile(t, d, "docs/plan.md", "first", 0)
	_, reader := agent(t, a, d, "docs", 0)
	move(t, d, start.Path, "outside.md")
	out, err := d.Stat(bg, "outside.md")
	must(t, err)
	putFile(t, d, out.Path, "elsewhere", out.Rev)
	move(t, d, out.Path, "docs/back.md")

	page, err := reader.History(bg, api.HistoryOptions{ID: start.ID})
	must(t, err)
	if page.More || len(page.Changes) != 3 {
		t.Fatalf("unexpected history: %+v", page)
	}
	back, gone := page.Changes[0], page.Changes[1]
	if back.Kind != api.OpRestore || back.From != "" || back.Entry.Path != "docs/back.md" ||
		gone.Kind != api.OpDelete || gone.From != "" || gone.Entry.Path != start.Path || !gone.Entry.Deleted ||
		page.Changes[2].Entry != start {
		t.Fatalf("unexpected grant boundary: %+v", page.Changes)
	}
}
