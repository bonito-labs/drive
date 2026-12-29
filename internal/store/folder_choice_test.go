package store

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestFolderChoiceAfterRename(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, err := d.Info(t.Context())
	must(t, err)
	narrow := func(path, id string) ([]grant, error) {
		var got []grant
		err := a.change(t.Context(), func(tx *txn, c caller) error {
			var err error
			got, err = tx.narrow(c, []api.Grant{{Drive: info.ID, Folder: path, FolderID: id}})
			return err
		})
		return got, err
	}

	chosen := apply(t, d, api.Op{Kind: api.OpMkdir, Path: "Invoices"})
	move(t, d, chosen.Path, "Paid")
	if _, err := narrow(chosen.Path, chosen.ID); api.CodeOf(err) != api.CodeNotFound {
		t.Errorf("after rename: got %v, want not found", err)
	}
	replacement := apply(t, d, api.Op{Kind: api.OpMkdir, Path: chosen.Path})
	if _, err := narrow(chosen.Path, chosen.ID); api.CodeOf(err) != api.CodeStale {
		t.Errorf("after replacement: got %v, want stale", err)
	}
	for _, id := range []string{replacement.ID, ""} {
		got, err := narrow(chosen.Path, id)
		must(t, err)
		if len(got) != 1 || got[0].folder != replacement.ID || got[0].path != chosen.Path {
			t.Errorf("folder ID %q: got %+v, want the replacement", id, got)
		}
	}
	if _, err := narrow("", replacement.ID); api.CodeOf(err) != api.CodeInvalid {
		t.Errorf("drive root with a folder ID: got %v, want invalid", err)
	}
	root, err := narrow("", "")
	must(t, err)
	if len(root) != 1 || root[0].folder != "" || root[0].path != "" {
		t.Errorf("drive root: got %+v, want the whole drive", root)
	}
}
