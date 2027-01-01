package store

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestPinnedManifestAfterFolderMove(t *testing.T) {
	a, d := person(t, fresh(t))
	first := putFile(t, d, "docs/work/run", "first", 0)
	_, reader := agent(t, a, d, "docs", 0)
	saved, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpPut, ID: first.ID, Base: first.Rev, Content: text("intermediate")},
		{Kind: api.OpPut, ID: first.ID, Base: first.Rev, Content: text("final"), Exec: true},
	}})
	must(t, err)
	last := saved.Results[1].Entry
	move(t, d, "docs/work", "docs/done")
	for _, want := range []api.Entry{last, first} {
		m, err := reader.Manifest(bg, want.ID, want.Rev)
		must(t, err)
		want.Path = "docs/done/run"
		if m.Entry != want {
			t.Fatalf("got %+v, want %+v", m.Entry, want)
		}
	}
	move(t, d, "docs/done", "outside")
	if _, err := reader.Manifest(bg, last.ID, last.Rev); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("pinned file outside the grant: %v", err)
	}
}
