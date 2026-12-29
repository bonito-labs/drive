package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestScopedSnapshotWithLegacyPages(t *testing.T) {
	m := apitest.NewMem("team")
	d := m.Open(apitest.Grant{Actor: api.Actor{User: "ada"}})
	mkdir := func(path string) int64 {
		t.Helper()
		op := api.Op{Kind: api.OpMkdir, Path: path}
		done, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
		if err != nil {
			t.Fatal(err)
		}
		return done.Seq
	}
	start := mkdir("shared")
	mkdir("other")
	first := mkdir("shared/b")
	pinned := mkdir("shared/c")
	mkdir("shared/a")
	mkdir("private")
	reader := m.Open(apitest.Grant{Actor: api.Actor{User: "bob"}, Prefix: "shared", ReadOnly: true})
	info, err := reader.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	// Decode each response as an older client would, then check the added field separately.
	read := func(handler driveFunc, path string, legacy any) {
		t.Helper()
		w := httptest.NewRecorder()
		if err := handler(w, httptest.NewRequest(http.MethodGet, path, nil), reader); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(w.Body.Bytes(), legacy); err != nil {
			t.Fatal(err)
		}
		var page struct {
			Snapshot *struct {
				Epoch string
				Seq   int64
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if s := page.Snapshot; s == nil || s.Epoch != info.Epoch || s.Seq != info.Seq {
			t.Errorf("%s returned snapshot %+v, want epoch %q at %d", path, s, info.Epoch, info.Seq)
		}
	}
	var list struct {
		Entries []api.Entry
		Cursor  string
	}
	read(getEntries, fmt.Sprintf("/entries?folder=shared&as_of=%d&limit=1", pinned), &list)
	if len(list.Entries) != 1 || list.Entries[0].Path != "shared/b" || list.Cursor == "" {
		t.Errorf("pinned listing: %+v", list)
	}
	var feed struct {
		Changes []api.Change
		Next    int64
		More    bool
	}
	read(getChanges, fmt.Sprintf("/changes?after=%d&limit=1", start), &feed)
	if len(feed.Changes) != 1 || feed.Changes[0].Entry.Path != "shared/b" || feed.Next != first || !feed.More {
		t.Errorf("first page of changes: %+v", feed)
	}
}
