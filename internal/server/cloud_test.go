package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/remote"
)

// shareStorage has every server of the test use one bucket.
func shareStorage(t *testing.T) *remote.Memory {
	bucket := remote.NewMemory()
	open, check := cloud.OpenObjects, cloud.CheckObjects
	cloud.OpenObjects = func(context.Context, cloud.Settings) (remote.Objects, error) { return bucket, nil }
	cloud.CheckObjects = func(context.Context, remote.Objects) error { return nil }
	t.Cleanup(func() { cloud.OpenObjects, cloud.CheckObjects = open, check })
	return bucket
}

func sharing(t *testing.T, data string) (*Server, string) {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	link := cloud.NewLink(data, "", cloud.Settings{Address: "https://hidden.supabase.co", Key: "k"}, log)
	if _, _, err := link.Look(t.Context()); err != nil { // as connecting does
		t.Fatal(err)
	}
	s, err := New(Config{Data: data, Name: "home", Cloud: link, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.writeLocalKey(); err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(s)
	t.Cleanup(func() { web.Close(); s.Close(); link.Close() })
	return s, web.URL
}

func TestSharedStorage(t *testing.T) {
	bucket, ctx := shareStorage(t), t.Context()
	var storage atomic.Pointer[chan struct{}]
	var broken atomic.Bool
	bucket.Before = func(ctx context.Context, _, _ string) error {
		if hang := storage.Load(); hang != nil {
			select {
			case <-*hang:
			case <-ctx.Done():
			}
		}
		if broken.Load() {
			return errors.New("disk of hidden.supabase.co broke")
		}
		return nil
	}
	dir := t.TempDir()
	a, url := sharing(t, filepath.Join(dir, "a"))
	made, err := a.Store.Setup(ctx, "Ada", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	owner := client.New(client.Config{URL: url, Token: made.Secret})
	robot, err := owner.CreateToken(ctx, api.TokenRequest{Label: "robot", Kind: api.AgentToken})
	if err != nil {
		t.Fatal(err)
	}
	b, urlB := sharing(t, filepath.Join(dir, "b"))

	browser, err := b.Store.NewSession(ctx, made.Info.ID)
	if err != nil {
		t.Fatal(err)
	}
	x := &site{t: t, s: b, url: urlB}
	until := func(what string, done func() bool) {
		t.Helper()
		for start := time.Now(); !done(); time.Sleep(5 * time.Millisecond) {
			if time.Since(start) > time.Minute {
				t.Fatal(what)
			}
		}
	}
	catching := func() bool {
		b.catchMu.Lock()
		defer b.catchMu.Unlock()
		return b.catching != nil
	}
	for name, look := range map[string]func(){
		"console": func() {
			if status, body, _ := x.ask("GET", "/v1/me?look=1", "", "Cookie", sessionCookie+"="+browser); status != 200 {
				t.Fatal(status, body)
			}
		},
		"command": func() {
			var state State
			if err := Local(ctx, filepath.Join(dir, "b"), urlB, "state?look", nil, &state, nil); err != nil || state.Cloud == nil || !state.Cloud.Late {
				t.Fatal(state, err)
			}
		},
	} {
		if _, err := owner.CreateDrive(ctx, name); err != nil {
			t.Fatal(err)
		}
		want := a.Store.Shared().Seq
		// The storage hangs, and that keeps nobody waiting.
		hang := make(chan struct{})
		storage.Store(&hang)
		look()
		if !catching() {
			t.Errorf("%s: it does not ask for news", name)
		}
		close(hang)
		until("it did not catch up", func() bool { return b.Store.Shared().Seq >= want && !catching() })
	}

	// What a command shows is from after the look.
	if _, err := owner.CreateDrive(ctx, "news"); err != nil {
		t.Fatal(err)
	}
	want := a.Store.Shared().Seq
	var state State
	if err := Local(ctx, filepath.Join(dir, "b"), urlB, "state?look", nil, &state, nil); err != nil || state.Cloud.Late || b.Store.Shared().Seq < want {
		t.Errorf("it answered before it looked: %+v %v", state.Cloud, err)
	}

	broken.Store(true)
	b.catchUp()
	until("no trouble is noted", func() bool { return b.cfg.Cloud.State().Message != "" })

	for _, who := range []struct {
		secret string
		all    bool
	}{{made.Secret, true}, {robot.Secret, false}} {
		me, err := client.New(client.Config{URL: urlB, Token: who.secret}).Me(ctx)
		if err != nil || !me.Server.Shared || me.Server.Notice == "" || strings.Contains(me.Server.Notice, "hidden") != who.all || !who.all && strings.Contains(me.Server.Notice, "disk") {
			t.Errorf("%+v %v", me.Server, err)
		}
	}
	drives, err := client.New(client.Config{URL: urlB, Token: robot.Secret}).Drives(ctx)
	if err != nil || len(drives) == 0 {
		t.Fatal(drives, err)
	}
	d, err := client.New(client.Config{URL: urlB, Token: robot.Secret, Patience: -1}).Open(ctx, drives[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: "x"}}})
	if api.CodeOf(err) != api.CodeUnavailable || strings.Contains(err.Error(), "hidden") {
		t.Errorf("an agent that cannot save hears %v", err)
	}
}

// Only shared data has to be looked after through its server.
func TestStoragePageOfSharedDrives(t *testing.T) {
	bucket, ctx := shareStorage(t), t.Context()
	s, url := sharing(t, t.TempDir())
	admin, err := s.Store.Setup(ctx, "Ada", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	guest, err := s.Store.AddUser(ctx, api.User{Name: "Bo"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Store.Issue(ctx, guest.ID, api.TokenRequest{Label: "bo", Kind: api.DeviceToken})
	if err != nil {
		t.Fatal(err)
	}
	x := &site{t: t, s: s, url: url}
	ask := func(method, path, body, token string) (int, string) {
		status, said, _ := x.ask(method, path, body, "Authorization", "Bearer "+token, "Content-Type", "application/json")
		return status, said
	}
	status, said := ask("GET", "/v1/storage", "", admin.Secret)
	if status != 200 || !strings.Contains(said, `"name":"hidden.supabase.co"`) || !strings.Contains(said, `"most"`) || strings.Contains(said, `"bucket"`) {
		t.Error(status, said)
	}
	if status, said := ask("POST", "/v1/storage", `{"bucket":"s3://x","keys":{"id":"a","secret":"b"}}`, admin.Secret); status != 409 || !strings.Contains(said, "shared storage") {
		t.Error(status, said)
	}
	for _, body := range []string{`{}`, `{"bytes":-1}`, `{"bytes":5}`} {
		if status, said := ask("POST", "/v1/storage/limit", body, admin.Secret); status != 400 {
			t.Error(body, status, said)
		}
	}
	if status, said := ask("POST", "/v1/storage/limit", `{"bytes":3000000000}`, admin.Secret); status != 200 || !strings.Contains(said, `"most":3000000000`) {
		t.Error(status, said)
	}
	for _, path := range []string{"/v1/storage", "/v1/storage/limit"} {
		if status, _ := ask("POST", path, `{"bytes":3000000000}`, other.Secret); status != 403 {
			t.Error(path, status)
		}
	}
	bucket.Before = func(context.Context, string, string) error { return remote.ErrRefused }
	for end := time.Now().Add(time.Minute); ; time.Sleep(5 * time.Millisecond) {
		if _, said = ask("GET", "/v1/storage", "", admin.Secret); strings.Contains(said, `"problem":"key"`) {
			break
		} else if time.Now().After(end) {
			t.Fatal(said)
		}
	}
}

func TestAdminNeedsSharedData(t *testing.T) {
	x := open(t)
	x.must(x.s.writeLocalKey())
	err := Local(t.Context(), x.s.cfg.Data, x.url, "admin", Admin{Do: "people"}, new([]api.User), nil)
	if api.CodeOf(err) != api.CodeInvalid {
		t.Fatal(err)
	}
}
