package server

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestRecentFolderReplaced(t *testing.T) {
	l := newLinking(t)
	ctx := t.Context()
	info, err := l.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	first := l.put("Notes/item", []byte("old"))
	dir, err := l.drive.Stat(ctx, "Notes")
	if err != nil {
		t.Fatal(err)
	}
	check := func(folder, id string, status int, want string) {
		t.Helper()
		query := url.Values{"folder": {folder}, "id": {id}}
		var body struct{ Files []struct{ ID string } }
		got := l.get(l.owner, "/v1/drives/"+info.ID+"/recent?"+query.Encode(), &body)
		if got != status || status == http.StatusOK && body.Files == nil {
			t.Fatalf("GET %v: status %d, files %#v", query, got, body.Files)
		}
		if want == "" && len(body.Files) != 0 || want != "" && (len(body.Files) != 1 || body.Files[0].ID != want) {
			t.Fatalf("GET %v: got %v, want %q", query, body.Files, want)
		}
	}
	check("Notes", dir.ID, http.StatusOK, first.ID)
	_, err = l.drive.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpMove, ID: dir.ID, Base: dir.Rev, To: "Archive"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	check("Notes", "", http.StatusNotFound, "")
	check("Notes", dir.ID, http.StatusOK, "")
	replacement := l.put("Notes/item", []byte("new"))
	check("Notes", dir.ID, http.StatusOK, "")
	check("Notes", "", http.StatusOK, replacement.ID)
	check("Archive", dir.ID, http.StatusOK, first.ID)
}
