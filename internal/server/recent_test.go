package server

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestRecentFiles(t *testing.T) {
	l := newLinking(t)
	ctx := t.Context()
	info, err := l.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		ID, Path string
		Actor    api.Actor
		Time     time.Time
	}
	get := func(folder string) []row {
		t.Helper()
		var body struct{ Files []row }
		if status := l.get(l.owner, "/v1/drives/"+info.ID+"/recent?folder="+url.QueryEscape(folder), &body); status != http.StatusOK {
			t.Fatalf("recent files: status %d", status)
		}
		return body.Files
	}
	if got := get(""); got == nil || len(got) != 0 {
		t.Fatalf("empty drive: %#v", got)
	}
	one := l.put("A + B/notes.md", []byte("one"))
	var ops []api.Op
	for i := range 1000 {
		ops = append(ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("Other/file%d", i), Content: &api.Content{Inline: []byte("x"), Size: 1}})
	}
	if _, err := l.drive.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: ops}); err != nil {
		t.Fatal(err)
	}
	if got := get("A + B"); len(got) != 1 || got[0].ID != one.ID || got[0].Path != one.Path || got[0].Actor != one.Actor || got[0].Time.IsZero() {
		t.Fatalf("folder after a large import elsewhere: %+v", got)
	}
	last := l.put("today.md", []byte("last"))
	if got := get(""); len(got) != 12 || got[0].ID != last.ID {
		t.Fatalf("last 12: %+v", got)
	}
}
