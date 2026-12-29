package server

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestFolderPicker(t *testing.T) {
	l := newLinking(t)
	ctx := t.Context()
	info, err := l.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	endpoint := "/v1/drives/" + info.ID + "/folders"
	type page struct {
		ID, Cursor string
		Seq        int64
		Entries    []map[string]string
	}
	read := func(query url.Values, status int) page {
		t.Helper()
		var got page
		if code := l.get(l.owner, endpoint+"?"+query.Encode(), &got); code != status {
			t.Fatalf("GET %v: status %d, want %d", query, code, status)
		}
		return got
	}
	if empty := read(nil, http.StatusOK); empty.ID != api.RootID || empty.Entries == nil || len(empty.Entries) != 0 || empty.Cursor != "" {
		t.Fatalf("empty root: %+v", empty)
	}
	l.put("A + B/a.txt", []byte("text"))
	l.put("A + B/first/inside/f", []byte("text"))
	l.put("A + B/other/f", []byte("text"))
	parent, err := l.drive.Stat(ctx, "A + B")
	if err != nil {
		t.Fatal(err)
	}
	current, err := l.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	query := url.Values{"folder": {parent.Path}, "id": {parent.ID}, "limit": {"1"}}
	for _, name := range []string{"first", "other"} {
		got := read(query, http.StatusOK)
		if got.ID != parent.ID || got.Seq != current.Seq || len(got.Entries) != 1 {
			t.Fatalf("page: %+v", got)
		}
		want, err := l.drive.Stat(ctx, parent.Path+"/"+name)
		if err != nil {
			t.Fatal(err)
		}
		child := got.Entries[0]
		if len(child) != 3 || child["id"] != want.ID || child["name"] != name || child["path"] != want.Path {
			t.Fatalf("wrong child or extra fields: %+v", child)
		}
		if (name == "first") != (got.Cursor != "") {
			t.Fatalf("cursor after %s: %q", name, got.Cursor)
		}
		query.Set("cursor", got.Cursor)
	}
	read(url.Values{"limit": {"bad"}}, http.StatusBadRequest)
	read(url.Values{"folder": {"A + B/a.txt"}}, http.StatusNotFound)
	_, err = l.drive.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMove, ID: parent.ID, Base: parent.Rev, To: "Archive"}}})
	if err != nil {
		t.Fatal(err)
	}
	read(query, http.StatusNotFound)
	l.put("A + B/replacement/f", []byte("new"))
	read(query, http.StatusConflict)
	query.Set("folder", "Archive")
	more := read(query, http.StatusOK)
	if more.Seq <= current.Seq || len(more.Entries) != 1 || more.Entries[0]["path"] != "Archive/first" {
		t.Fatalf("moved folder: %+v", more)
	}
}

func TestFolderPickerLiveAgent(t *testing.T) {
	l := newLinking(t)
	ctx := t.Context()
	info, err := l.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a, err := l.server.Store.Account(l.owner, "")
	if err != nil {
		t.Fatal(err)
	}
	actor, err := a.CreateToken(ctx, api.TokenRequest{Kind: api.AgentToken, Label: "Picker"})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if code := l.get(actor.Secret, "/v1/drives/"+info.ID+"/folders", &got); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if active := l.working(l.owner, info.ID); len(active) != 1 || active[0].Token != actor.Info.ID || len(active[0].Files) != 0 {
		t.Fatalf("folder browsing changed activity semantics: %+v", active)
	}
}
