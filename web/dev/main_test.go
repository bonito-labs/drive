package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/server"
)

func seeded(t *testing.T, kind string) (*server.Server, started) {
	t.Helper()
	clock := &clock{}
	srv, err := server.New(server.Config{Data: t.TempDir(), Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	info, err := seed(srv, clock, "http://127.0.0.1:1", kind)
	if err != nil {
		t.Fatal(err)
	}
	return srv, info
}

func open(t *testing.T, srv *server.Server, token, drive string) api.Drive {
	t.Helper()
	account, err := srv.Account(token)
	if err != nil {
		t.Fatal(err)
	}
	d, err := account.Open(context.Background(), drive)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func list(t *testing.T, d api.Drive, opt api.ListOptions) (all []api.Entry) {
	t.Helper()
	for {
		page, err := d.List(context.Background(), opt)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page.Entries...)
		if opt.Cursor = page.Cursor; opt.Cursor == "" {
			return all
		}
	}
}

func TestDemoSeed(t *testing.T) {
	srv, info := seeded(t, "demo")
	d := open(t, srv, info.Token, "Field notes")
	files, copies, agents := 0, 0, 0
	for _, e := range list(t, d, api.ListOptions{Recursive: true}) {
		if e.Kind != api.File {
			continue
		}
		files++
		if strings.Contains(e.Name, "(conflict ") {
			copies++
		}
		if e.Actor.Kind == api.AgentToken {
			agents++
		}
	}
	deleted := len(list(t, d, api.ListOptions{Deleted: true}))
	roadmap, err := d.History(context.Background(), api.HistoryOptions{Path: "Plan/Roadmap.md"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := d.History(context.Background(), api.HistoryOptions{Session: "claude-9b2e"})
	if err != nil {
		t.Fatal(err)
	}
	if files < 45 || copies != 3 || agents < 6 || deleted < 4 || len(roadmap.Changes) < 9 || len(session.Changes) != 7 {
		t.Errorf("files %d, copies %d, by agents %d, deleted %d, versions %d, session %d", files, copies, agents, deleted, len(roadmap.Changes), len(session.Changes))
	}
	newest, oldest := roadmap.Changes[0].Time, roadmap.Changes[len(roadmap.Changes)-1].Time
	if newest.Sub(oldest) < 48*time.Hour || time.Since(oldest) < 7*24*time.Hour {
		t.Errorf("history runs from %v to %v", oldest, newest)
	}
	for _, link := range []string{info.Signin, info.ViewerSignin} {
		_, code, _ := strings.Cut(link, "#")
		if _, err := srv.Store.RedeemLink(context.Background(), code, "test", ""); err != nil {
			t.Error(err)
		}
	}
}

func TestManySeed(t *testing.T) {
	srv, info := seeded(t, "many")
	d := open(t, srv, info.Token, "Archive")
	if got := len(list(t, d, api.ListOptions{Folder: "readings"})); got != 10000 {
		t.Errorf("%d files", got)
	}
}

func TestRunRemovesItsData(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	ctx, cancel := context.WithCancel(context.Background())
	out, in := io.Pipe()
	done := make(chan error)
	go func() { done <- run(ctx, options{addr: "127.0.0.1:0", seed: "empty"}, in) }()
	var info started
	if err := json.NewDecoder(out).Decode(&info); err != nil {
		t.Fatal(err)
	}
	page, err := http.Get(info.URL + "/d/x")
	if err != nil {
		t.Fatal(err)
	}
	page.Body.Close()
	if page.StatusCode != http.StatusOK {
		t.Errorf("console = %d", page.StatusCode)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(tmp); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v %v", left, err)
	}
}
