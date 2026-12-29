package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

func TestPagesSayTheirSnapshot(t *testing.T) {
	l := newLinking(t)
	check := func(fresh bool) {
		t.Helper()
		info, err := l.drive.Info(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if info.Epoch == "" || fresh != (info.Seq == 0) {
			t.Fatalf("fresh %v, but the drive is at %+v", fresh, info)
		}
		want := api.Snapshot{Epoch: info.Epoch, Seq: info.Seq}
		for _, path := range []string{"/entries", "/changes?after=0"} {
			var page struct {
				Snapshot struct {
					Epoch *string
					Seq   *int64
				}
			}
			if status := l.get(l.owner, "/v1/drives/"+info.ID+path, &page); status != http.StatusOK {
				t.Fatalf("%s: status %d", path, status)
			}
			got := page.Snapshot
			if got.Epoch == nil || got.Seq == nil || *got.Epoch != want.Epoch || *got.Seq != want.Seq {
				t.Errorf("%s: the snapshot is not %+v, or leaves out a key", path, want)
			}
		}
		var history map[string]json.RawMessage
		if status := l.get(l.owner, "/v1/drives/"+info.ID+"/history", &history); status != http.StatusOK {
			t.Fatalf("history: status %d", status)
		}
		if got, ok := history["snapshot"]; ok || history["changes"] == nil {
			t.Errorf("history: snapshot %s, changes %s", got, history["changes"])
		}
		entries, changes := snapshots(t, l.drive)
		if entries == nil || *entries != want || changes == nil || *changes != want {
			t.Errorf("the client read %+v and %+v, want %+v", entries, changes, want)
		}
	}
	check(true)
	l.put("a.txt", []byte("a"))
	check(false)
}

func TestPagesOfAnOlderServer(t *testing.T) {
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := `{"id":"drv_old","name":"test","seq":0,"epoch":"e"}`
		switch {
		case strings.HasSuffix(r.URL.Path, "/entries"):
			body = `{"entries":[]}`
		case strings.HasSuffix(r.URL.Path, "/changes"):
			body = `{"changes":[],"next":0,"more":false}`
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, body)
	}))
	t.Cleanup(old.Close)
	d, err := client.New(client.Config{URL: old.URL, Token: "bon_x", Patience: -1}).Open(t.Context(), "test")
	if err != nil {
		t.Fatal(err)
	}
	if entries, changes := snapshots(t, d); entries != nil || changes != nil {
		t.Errorf("made up %+v and %+v", entries, changes)
	}
}

func snapshots(t *testing.T, d api.Drive) (entries, changes *api.Snapshot) {
	t.Helper()
	list, err := d.List(t.Context(), api.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	feed, err := d.Changes(t.Context(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return list.Snapshot, feed.Snapshot
}
