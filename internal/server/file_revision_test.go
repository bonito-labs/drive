package server

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func (l *linking) changeFiles(ops ...api.Op) []api.OpResult {
	l.t.Helper()
	result, err := l.drive.Commit(l.t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: ops})
	if err != nil {
		l.t.Fatal(err)
	}
	return result.Results
}

func TestPinnedFileAfterMove(t *testing.T) {
	l := newLinking(t)
	// Two files in one commit share a revision number. A new occupant of
	// the old path can therefore answer a request for the wrong file.
	made := l.changeFiles(
		api.Op{Kind: api.OpPut, Path: "Work/notes.txt", Content: &api.Content{Size: 5, Inline: []byte("first")}},
		api.Op{Kind: api.OpPut, Path: "other.txt", Content: &api.Content{Size: 5, Inline: []byte("other")}},
	)
	first, other := made[0].Entry, made[1].Entry
	path := l.url + "/v1/drives/test/files/" + first.Path
	rev := strconv.FormatInt(first.Rev, 10)
	pinned := path + "?rev=" + rev + "&id=" + first.ID
	get := func(url string, status int, want string, headers ...string) http.Header {
		t.Helper()
		r, body := fetch(t, "GET", url, append([]string{"Authorization", "Bearer " + l.owner}, headers...)...)
		if r.StatusCode != status || status < 300 && string(body) != want {
			t.Errorf("GET %s: %d %q, want %d %q", url, r.StatusCode, body, status, want)
		}
		return r.Header
	}
	get(path, 200, "first")
	get(path+"?rev="+rev, 200, "first")
	for _, q := range []string{
		"?id=" + first.ID, "?id=" + first.ID + "&rev=0", "?id=" + first.ID + "&rev=-1",
		"?id=&rev=" + rev, "?id=" + first.ID + "&rev=x",
	} {
		get(path+q, 400, "")
	}
	get(pinned+"x", 404, "")
	folder, err := l.drive.Stat(t.Context(), "Work")
	if err != nil {
		t.Fatal(err)
	}
	l.changeFiles(api.Op{Kind: api.OpMove, ID: folder.ID, Base: folder.Rev, To: "Archive"})
	get(path, 404, "")
	get(pinned, 200, "first")
	moved := l.changeFiles(
		api.Op{Kind: api.OpMove, ID: first.ID, Base: first.Rev, To: "Archive/today.md"},
		api.Op{Kind: api.OpMove, ID: other.ID, Base: other.Rev, To: first.Path},
	)[0].Entry
	get(path, 200, "other")
	get(path+"?rev="+rev, 200, "other")
	h := get(pinned+"&download=1", 206, "irs", "Range", "bytes=1-3")
	if h.Get("Bonito-Id") != first.ID || h.Get("Bonito-Rev") != rev ||
		!strings.HasPrefix(h.Get("Content-Disposition"), "attachment; filename=\"today.md\"") || h.Get("Cache-Control") != "private, no-cache" {
		t.Errorf("revision headers: %v", h)
	}
	l.changeFiles(api.Op{Kind: api.OpDelete, ID: moved.ID, Base: moved.Rev})
	get(pinned, 404, "")
}

func TestPinnedFileScopeAndDraft(t *testing.T) {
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
	old := l.put("Before/note.txt", []byte("old"))
	l.put("Shared/other.txt", []byte("other"))
	scoped, err := a.CreateToken(ctx, api.TokenRequest{Label: "reader", Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Folder: "Shared"}}})
	if err != nil {
		t.Fatal(err)
	}
	inside := l.changeFiles(api.Op{Kind: api.OpMove, ID: old.ID, Base: old.Rev, To: "Shared/note.txt"})[0].Entry
	read := func(drive, token string, rev int64, want int) {
		t.Helper()
		url := fmt.Sprintf("%s/v1/drives/%s/files/Shared/note.txt?rev=%d&id=%s", l.url, drive, rev, old.ID)
		r, body := fetch(t, "GET", url, "Authorization", "Bearer "+token)
		if r.StatusCode != want || want == 200 && string(body) != "old" {
			t.Errorf("revision %d: %d %q, want status %d", rev, r.StatusCode, body, want)
		}
	}
	read(info.ID, scoped.Secret, old.Rev, 404)
	read(info.ID, scoped.Secret, inside.Rev, 200)
	draft, err := a.CreateDraft(ctx, info.ID, api.DraftRequest{Name: "Notes"})
	if err != nil {
		t.Fatal(err)
	}
	outside := l.changeFiles(api.Op{Kind: api.OpMove, ID: old.ID, Base: inside.Rev, To: "After/note.txt"})[0].Entry
	read(info.ID, scoped.Secret, inside.Rev, 404)
	read(info.ID, l.owner, inside.Rev, 200)
	l.changeFiles(api.Op{Kind: api.OpDelete, ID: outside.ID, Base: outside.Rev})
	read(info.ID, l.owner, inside.Rev, 404)
	read(draft.ID, l.owner, inside.Rev, 200)
}
