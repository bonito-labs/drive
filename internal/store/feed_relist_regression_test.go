package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestHistoryRelist(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	g, err := in.Stat(bg, "p/g")
	must(t, err)
	// The deep moves exhaust the story budget. Only one folder moves, so
	// listAgain puts the second change on an unrelated file.
	deep := "q" + strings.Repeat("/a", 1900)
	commitPaths(t, all, api.Op{Kind: api.OpMkdir, Path: deep})
	ops := make([]api.Op, api.MaxOps)
	for i := range ops {
		ops[i] = put(fmt.Sprintf("%s/%d", deep, i), text("x"))
	}
	made, err := all.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
	must(t, err)
	for i, r := range made.Results {
		ops[i] = api.Op{Kind: api.OpMove, ID: r.Entry.ID, Base: r.Entry.Rev, To: fmt.Sprintf("%s/to %d", deep, i)}
	}
	p, err := all.Stat(bg, "p")
	must(t, err)
	ops[0] = api.Op{Kind: api.OpMove, ID: p.ID, Base: p.Rev, To: "z"}
	_, err = all.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
	must(t, err)
	want := []string{"move z/g from p/g", "restore z/g"}
	if got := brief(feedAfter(t, in, made.Seq)); !slices.Equal(got, []string{"restore z/g", "move z/g from p/g"}) {
		t.Fatalf("feed %q", got)
	}
	for _, opt := range []api.HistoryOptions{{ID: g.ID}, {Path: "z/g"}} {
		opt.Limit = 1
		page, err := in.History(bg, opt)
		must(t, err)
		if got := brief(page.Changes); !slices.Equal(got, want) {
			t.Errorf("%+v: told %q, want %q", opt, got, want)
		}
	}
	page, err := in.History(bg, api.HistoryOptions{Path: "p/g", Limit: 1})
	must(t, err)
	if got := brief(page.Changes); !slices.Equal(got, want[:1]) {
		t.Fatalf("old path: got %q, want %q", got, want[:1])
	}
}
