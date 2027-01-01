package store

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestUndoSharedCreateMovedBeforeDelete(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	create := put("x", text("same"))
	file := apply(t, d, create)
	apply(t, d, create)
	req := api.CommitRequest{
		Key: api.NewKey(), Undoes: []int64{file.Rev}, Deletes: api.GuardMeant,
		Ops: []api.Op{
			{Kind: api.OpMove, ID: file.ID, Base: file.Rev, To: "y"},
			{Kind: api.OpDelete, ID: file.ID, Base: file.Rev},
		},
	}
	if _, err := d.Commit(bg, req); api.CodeOf(err) != api.CodeStale {
		t.Fatalf("unreviewed move and delete: %v", err)
	}
	if got, err := d.Stat(bg, file.Path); err != nil || got != file {
		t.Fatal(got, err)
	}
	req.Key = api.NewKey()
	req.SharedUndo = map[string]int64{file.ID: file.Rev}
	_, err := d.Commit(bg, req)
	must(t, err)
	for _, path := range []string{file.Path, "y"} {
		if _, err := d.Stat(bg, path); api.CodeOf(err) != api.CodeNotFound {
			t.Fatal("reviewed delete", path, err)
		}
	}
}
