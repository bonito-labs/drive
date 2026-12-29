package store

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestDeviceReadsRespectFolderGrant(t *testing.T) {
	a, d := person(t, fresh(t))
	hidden := putFile(t, d, "other/result", "other", 0)
	seen := putFile(t, d, "team/result", "seen", 0)
	_, view := agent(t, a, d, "team", 0)
	reads := []api.Read{{ID: hidden.ID, Rev: hidden.Rev}}
	for _, want := range []bool{false, true} {
		prefix := "team/first-"
		if want {
			prefix = "team/second-"
			reads = append(reads, api.Read{ID: seen.ID, Rev: seen.Rev})
		}
		saved, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Reads: reads, Ops: []api.Op{
			put(prefix+"a", text("a")), put(prefix+"b", text("b")),
		}})
		must(t, err)
		commit, err := view.CommitAt(bg, saved.Seq)
		must(t, err)
		if want && (len(commit.Reads) != 1 || commit.Reads[0].ID != seen.ID) || !want && len(commit.Reads) != 0 {
			t.Fatalf("unexpected visible reads: %v", commit.Reads)
		}
		page, err := view.History(bg, api.HistoryOptions{Limit: 1, ForStale: true})
		must(t, err)
		if len(page.Changes) != 2 {
			t.Fatal(page)
		}
		for _, c := range page.Changes {
			if c.DeviceReads != want {
				t.Errorf("%s: DeviceReads = %t, want %t", c.Entry.Path, c.DeviceReads, want)
			}
		}
	}
}

// The same commit temporarily moves the parent outside the grant. A
// private rewrite back to A must not be detectable from the public put.
func TestSameContentRespectsFolderGrant(t *testing.T) {
	a, d := person(t, fresh(t))
	e := putFile(t, d, "docs/work/run", "A", 0)
	_, reader := agent(t, a, d, "docs", 0)
	parent, err := d.Stat(bg, "docs/work")
	must(t, err)
	move := func(to string) api.Op {
		return api.Op{Kind: api.OpMove, ID: parent.ID, Base: parent.Rev, To: to}
	}
	write := func(s string, exec bool) api.Op {
		return api.Op{Kind: api.OpPut, ID: e.ID, Base: e.Rev, Content: text(s), Exec: exec}
	}
	_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		move("elsewhere"), write("B", false), write("A", false), move("docs/work"), write("A", true),
	}})
	must(t, err)
	for _, view := range []api.Drive{d, reader} {
		page, err := view.History(bg, api.HistoryOptions{ID: e.ID, ForStale: true, Limit: 1})
		must(t, err)
		if len(page.Changes) == 0 || page.Changes[0].SameContent != (view == reader) {
			t.Fatalf("scoped=%t, got %+v", view == reader, page)
		}
	}
}
