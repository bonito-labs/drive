package store

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// A path filter can omit an earlier restore, but a grant must still hide it.
func TestRestoredHintRespectsGrant(t *testing.T) {
	for _, dir := range []string{"docs/tmp", "private"} {
		a, d := person(t, fresh(t))
		e := putFile(t, d, "docs/work/run", "A", 0)
		_, reader := agent(t, a, d, "docs", 0)
		later := putFile(t, d, e.Path, "B", e.Rev)
		parent, err := d.Stat(bg, "docs/work")
		must(t, err)
		move := func(to string) api.Op { return api.Op{Kind: api.OpMove, ID: parent.ID, Base: parent.Rev, To: to} }
		_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
			move(dir), {Kind: api.OpRestore, ID: e.ID, Base: later.Rev, RestoreRev: e.Rev},
			move("docs/work"), {Kind: api.OpPut, ID: e.ID, Base: later.Rev, Exec: true, Content: text("A")},
		}})
		must(t, err)
		for _, view := range []api.Drive{d, reader} {
			for _, stale := range []bool{false, true} {
				page, err := view.History(bg, api.HistoryOptions{Path: e.Path, Limit: 1, ForStale: stale})
				must(t, err)
				want := stale && (view == d || dir == "docs/tmp")
				if len(page.Changes) != 1 || page.Changes[0].Kind != api.OpPut || page.Changes[0].Restored != want {
					t.Fatalf("%s reader=%t stale=%t: want hint=%t, got %+v", dir, view == reader, stale, want, page.Changes)
				}
			}
		}
	}
}
