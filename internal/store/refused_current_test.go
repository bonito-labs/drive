package store

import (
	"errors"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestRefusalNamesOnlyStoredEntries(t *testing.T) {
	_, stored := person(t, fresh(t))
	mem := apitest.NewMem("team").Open(apitest.Grant{Actor: api.Actor{User: "u1", Name: "Ann"}})
	for name, d := range map[string]api.Drive{"store": stored, "memory": mem} {
		t.Run(name, func(t *testing.T) {
			first := fzPut("scripts/Run.sh", "one", 0)
			second := fzPut("scripts/run.sh", "two", 0)
			refuse := func(ops ...api.Op) *api.Entry {
				t.Helper()
				_, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
				var e *api.Error
				if !errors.As(err, &e) || e.Code != api.CodeExists || e.Op != len(ops)-1 {
					t.Fatalf("unexpected refusal: %+v", err)
				}
				return e.Current
			}

			current := refuse(first, second)
			if _, err := d.Stat(bg, first.Path); api.CodeOf(err) != api.CodeNotFound {
				t.Fatalf("first file after refusal: %v", err)
			}
			if current != nil {
				t.Errorf("refusal names a rolled-back entry as current: %+v", current)
			}

			saved := apply(t, d, first)
			if e := refuse(second); e == nil || e.ID != saved.ID || e.Rev != saved.Rev || e.Path != first.Path {
				t.Fatalf("want current entry %+v, got %+v", saved, e)
			}

			replace := fzPut(first.Path, "replacement", saved.Rev)
			e := refuse(replace, second)
			if e == nil || e.ID != saved.ID || e.Path != saved.Path || e.Rev != saved.Rev || e.CID != saved.CID {
				t.Fatalf("want persisted entry %+v after rejected replacement, got %+v", saved, e)
			}
			reads(t, d, saved.ID, 0, []byte("one"))
		})
	}
}

func TestRefusalNamesOnlyStoredFolders(t *testing.T) {
	_, d := person(t, fresh(t))
	first := put("project/Docs/guide.md", text("guide"))
	second := put("project/docs/index.md", text("index"))
	refuse := func(ops ...api.Op) *api.Entry {
		t.Helper()
		_, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
		var e *api.Error
		if !errors.As(err, &e) || e.Code != api.CodeExists || e.Op != len(ops)-1 {
			t.Fatalf("expected a folder collision at op %d, got %v", len(ops)-1, err)
		}
		return e.Current
	}

	if current := refuse(first, second); current != nil {
		t.Errorf("refusal reports a rolled-back folder as current: %+v", current)
	}
	if _, err := d.Stat(bg, "project"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("expected no implicit parents after refusal, got %v", err)
	}

	guide := apply(t, d, first)
	folder, err := d.Stat(bg, "project/Docs")
	must(t, err)
	current := refuse(second)
	if current == nil || current.Kind != api.Folder || current.ID != guide.Parent ||
		current.ID != folder.ID || current.Path != folder.Path || current.Rev != folder.Rev {
		t.Fatalf("want persisted parent %+v, got %+v", folder, current)
	}
}
