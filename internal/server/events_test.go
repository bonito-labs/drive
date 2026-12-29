package server

import (
	"bufio"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

func TestEventsTellWhatWaits(t *testing.T) {
	l := newLinking(t)
	ctx := t.Context()
	info, err := l.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ops []api.Op
	for i := range 30 {
		n := l.put(fmt.Sprintf("old/%d.txt", i), []byte("x"))
		ops = append(ops, api.Op{Kind: api.OpDelete, ID: n.ID, Base: n.Rev})
	}
	l.put("other/a.txt", []byte("x"))
	me, err := l.server.Store.Account(l.owner, "")
	if err != nil {
		t.Fatal(err)
	}
	who, err := me.Me(ctx)
	if err != nil {
		t.Fatal(err)
	}
	agent := func(folder string) string {
		token, err := l.server.Store.Issue(ctx, who.User.ID, api.TokenRequest{Label: "agent " + folder, Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Folder: folder, Write: true}}})
		if err != nil {
			t.Fatal(err)
		}
		return token.Secret
	}
	listen := func(token string) <-chan string {
		req, _ := http.NewRequestWithContext(ctx, "GET", l.url+"/v1/drives/"+info.ID+"/events?after=99999", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 200 {
			t.Fatal(resp, err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		lines := make(chan string, 100)
		scan := bufio.NewScanner(resp.Body)
		if !scan.Scan() || scan.Text() != ": connected" {
			t.Fatalf("%q", scan.Text())
		}
		go func() {
			for scan.Scan() {
				if text := scan.Text(); text != "" && text != ": ping" {
					lines <- text
				}
			}
		}()
		return lines
	}
	next := func(lines <-chan string, want string) {
		t.Helper()
		for _, want := range []string{want, "data: {}"} {
			select {
			case got := <-lines:
				if got != want {
					t.Fatalf("%q, want %q", got, want)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("no %q", want)
			}
		}
	}

	helper := agent("")
	person, stranger := listen(l.owner), listen(agent("other"))
	drive, err := client.New(client.Config{URL: l.url, Token: helper}).Open(ctx, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := drive.Commit(ctx, api.CommitRequest{Key: "all", Ops: ops}); api.CodeOf(err) != api.CodeHeld {
		t.Fatal(err)
	}
	next(person, "event: holds")
	next(listen(l.owner), "event: holds")

	holds, err := l.drive.Holds(ctx)
	if err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}
	if _, err := l.drive.SettleHold(ctx, holds[0].ID, false, ""); err != nil {
		t.Fatal(err)
	}
	next(person, "event: holds")
	select {
	case got := <-stranger:
		t.Fatalf("an agent for another folder heard %q", got)
	case <-time.After(300 * time.Millisecond):
	}
}
