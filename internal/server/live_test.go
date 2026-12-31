package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/history"
)

func (l *linking) get(token, path string, v any) int {
	l.t.Helper()
	req, _ := http.NewRequest("GET", l.url+path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusOK {
		if err := json.NewDecoder(res.Body).Decode(v); err != nil {
			l.t.Fatal(err)
		}
	}
	return res.StatusCode
}

func (l *linking) working(token, drive string) []Working {
	l.t.Helper()
	var body struct{ Working []Working }
	if status := l.get(token, "/v1/drives/"+drive+"/live", &body); status != http.StatusOK {
		l.t.Fatalf("status %d", status)
	}
	return body.Working
}

func TestLive(t *testing.T) {
	l := newLinking(t)
	ctx := t.Context()
	info, err := l.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	l.server.live.now = func() time.Time { return now }
	issue := func(user, label string, kind api.TokenKind, grants ...api.Grant) (string, string) {
		t.Helper()
		token, err := l.server.Store.Issue(ctx, user, api.TokenRequest{Label: label, Kind: kind, Grants: grants})
		if err != nil {
			t.Fatal(err)
		}
		return token.Secret, token.Info.ID
	}
	me, err := l.server.Store.Account(l.owner, "")
	if err != nil {
		t.Fatal(err)
	}
	who, err := me.Me(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.server.Store.AddUser(ctx, api.User{ID: "usr_ada", Name: "Ada"}); err != nil {
		t.Fatal(err)
	}
	if err := me.SetMember(ctx, info.ID, "usr_ada", api.Viewer); err != nil {
		t.Fatal(err)
	}
	ada, _ := issue("usr_ada", "phone", api.DeviceToken)

	plan := l.put("plans/plan.md", []byte("one\n"))
	secret := l.put("secret/pay.md", []byte("ten\n"))
	if got := l.working(l.owner, info.ID); len(got) != 0 {
		t.Fatalf("a person's own device counts as an agent: %+v", got)
	}

	codex, id := issue(who.User.ID, "Codex", api.AgentToken)
	agent, err := client.New(client.Config{URL: l.url, Token: codex, Session: "s1"}).Open(ctx, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []api.Entry{secret, plan} {
		if _, err := agent.Manifest(ctx, e.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := agent.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpPut, ID: plan.ID, Base: plan.Rev, Content: &api.Content{Size: 4, Inline: []byte("two\n")}},
	}}); err != nil {
		t.Fatal(err)
	}
	got := l.working(l.owner, info.ID)
	if len(got) != 1 || got[0].Token != id || got[0].Actor.Label != "Codex" || len(got[0].Files) != 2 {
		t.Fatalf("got %+v", got)
	}
	if f := got[0].Files; f[0].Path != "plans/plan.md" || f[0].Did != "changed" || f[1].Path != "secret/pay.md" || f[1].Did != "read" {
		t.Fatalf("files %+v", f)
	}

	if _, err := agent.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: secret.ID, Base: secret.Rev}}}); err != nil {
		t.Fatal(err)
	}
	if f := l.working(l.owner, info.ID)[0].Files; len(f) != 2 || f[0].Did != "deleted" || f[0].Path != "secret/pay.md" {
		t.Fatalf("after a delete: %+v", f)
	}

	if got := l.working(ada, info.ID); len(got) != 1 || got[0].Token != "" {
		t.Fatalf("someone else's agent is shown with its token: %+v", got)
	}
	inside, _ := issue(who.User.ID, "Narrow", api.AgentToken, api.Grant{Drive: info.ID, Folder: "plans"})
	if got := l.working(inside, info.ID); len(got) != 1 || len(got[0].Files) != 1 || got[0].Files[0].ID != plan.ID ||
		!got[0].Last.Equal(got[0].Files[0].Time) || !got[0].Started.Equal(got[0].Files[0].Time) {
		t.Fatalf("a narrow access sees %+v", got)
	}

	if _, err := me.RevokeToken(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Info(ctx); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatalf("the agent goes on after its access ended: %v", err)
	}
	for _, one := range l.working(l.owner, info.ID) {
		if one.Actor.Label == "Codex" {
			t.Fatal("an agent whose access ended still works")
		}
	}

	now = now.Add(working + time.Second)
	if got := l.working(l.owner, info.ID); len(got) != 0 {
		t.Fatalf("after a while: %+v", got)
	}
}

func TestLiveInDraft(t *testing.T) {
	l := newLinking(t)
	ctx := t.Context()
	info, err := l.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	l.put("plan.md", []byte("one\n"))
	me, err := l.server.Store.Account(l.owner, "")
	if err != nil {
		t.Fatal(err)
	}
	draft, err := me.CreateDraft(ctx, info.ID, api.DraftRequest{Name: "rewrite"})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := me.CreateToken(ctx, api.TokenRequest{Label: "Codex", Kind: api.AgentToken})
	if err != nil {
		t.Fatal(err)
	}
	d, err := client.New(client.Config{URL: l.url, Token: agent.Secret}).Open(ctx, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpPut, Path: "new.md", Content: &api.Content{Size: 1, Inline: []byte("x")}},
	}}); err != nil {
		t.Fatal(err)
	}
	got := l.working(l.owner, info.ID)
	if len(got) != 1 || got[0].Draft != "rewrite" || len(got[0].Files) != 1 || got[0].Files[0].Path != "new.md" {
		t.Fatalf("got %+v", got)
	}
}

func TestLiveInDraftsForEachCaller(t *testing.T) {
	l := newLinking(t)
	ctx := t.Context()
	now := time.Now()
	l.server.live.now = func() time.Time { return now }
	info, err := l.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	l.put("plans/plan.md", []byte("one\n"))
	me, err := l.server.Store.Account(l.owner, "")
	if err != nil {
		t.Fatal(err)
	}
	issue := func(label string, grants ...api.Grant) string {
		t.Helper()
		token, err := me.CreateToken(ctx, api.TokenRequest{Label: label, Kind: api.AgentToken, Grants: grants})
		if err != nil {
			t.Fatal(err)
		}
		return token.Secret
	}
	codex := issue("Codex")
	work := func(drive, path string) {
		t.Helper()
		d, err := client.New(client.Config{URL: l.url, Token: codex}).Open(ctx, drive)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
			{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 1, Inline: []byte("x")}},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	draft := func(drive, name, folder string) string {
		t.Helper()
		made, err := me.CreateDraft(ctx, drive, api.DraftRequest{Name: name, Folder: folder})
		if err != nil {
			t.Fatal(err)
		}
		return made.ID
	}
	other, err := me.CreateDrive(ctx, "other")
	if err != nil {
		t.Fatal(err)
	}
	whole, part := draft(info.ID, "whole", ""), draft(info.ID, "part", "plans")
	draft(info.ID, "idle", "")
	work(whole, "plans/whole.md")
	now = now.Add(time.Minute)
	work(part, "plans/part.md")
	work(draft(other.ID, "elsewhere", ""), "other.md")

	callers := []struct{ name, token string }{
		{"owner", l.owner},
		{"agent", issue("Whole")},
		{"folder", issue("Narrow", api.Grant{Drive: info.ID, Folder: "plans", Write: true})},
		{"reader", issue("Reader", api.Grant{Drive: info.ID})},
		{"elsewhere", issue("Elsewhere", api.Grant{Drive: info.ID, Folder: "plans"}, api.Grant{Drive: other.ID})},
	}
	see := func(when string, want ...string) {
		t.Helper()
		for i, c := range callers {
			got := ""
			for _, one := range l.working(c.token, info.ID) {
				got += one.Draft + ":"
				for _, f := range one.Files {
					got += f.Path + " "
				}
			}
			if got != want[i] {
				t.Errorf("%s, %s sees %q, want %q", when, c.name, got, want[i])
			}
		}
	}
	both, only := "part:plans/part.md whole:plans/whole.md ", "part:plans/part.md "
	see("in two drafts", both, both, only, both, only)
	now = now.Add(working - time.Minute)
	see("at the end of the five minutes", both, both, only, both, only)
	now = now.Add(1)
	see("just after them", only, only, only, only, only)
	if err := me.DropDraft(ctx, part); err != nil {
		t.Fatal(err)
	}
	see("after a drop", "", "", "", "", "")
	if err := me.ReopenDraft(ctx, part); err != nil {
		t.Fatal(err)
	}
	see("open again", only, only, only, only, only)
}

func TestLiveDoesNotCountChangesOfDrafts(t *testing.T) {
	l := newLinking(t)
	ctx := t.Context()
	info, err := l.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	me, err := l.server.Store.Account(l.owner, "")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := me.CreateToken(ctx, api.TokenRequest{Label: "Codex", Kind: api.AgentToken})
	if err != nil {
		t.Fatal(err)
	}
	draft, err := me.CreateDraft(ctx, info.ID, api.DraftRequest{Name: "large"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := client.New(client.Config{URL: l.url, Token: agent.Secret}).Open(ctx, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	change := func(from, to int) {
		t.Helper()
		var ops []api.Op
		for i := from; i < to; i++ {
			ops = append(ops, api.Op{Kind: api.OpPut, Path: fmt.Sprint(i), Content: &api.Content{Size: 1, Inline: []byte("x")}})
		}
		if _, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: ops}); err != nil {
			t.Fatal(err)
		}
	}
	cost := func() float64 {
		t.Helper()
		if got := l.working(l.owner, info.ID); len(got) != 1 || got[0].Draft != "large" || len(got[0].Files) != liveFiles {
			t.Fatalf("got %+v", got)
		}
		return testing.AllocsPerRun(20, func() { l.working(l.owner, info.ID) })
	}
	change(0, liveFiles)
	few := cost()
	change(liveFiles, liveFiles+400)
	if many := cost(); many > few+400 {
		t.Fatalf("%.0f allocations with %d changes in the draft, %.0f with 400 more", few, liveFiles, many)
	}
}

func TestInputsRoute(t *testing.T) {
	l := newLinking(t)
	info, err := l.drive.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	source := l.put("numbers.csv", []byte("1\n"))
	result, err := l.drive.Commit(t.Context(), api.CommitRequest{
		Key: api.NewKey(), Reads: []api.Read{{ID: source.ID, Rev: source.Rev}},
		Ops: []api.Op{{Kind: api.OpPut, Path: "report.md", Content: &api.Content{Size: 1, Inline: []byte("r")}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	report := "/v1/drives/" + info.ID + "/inputs?id=" + result.Results[0].Entry.ID
	var origin history.Origin
	if status := l.get(l.owner, report, &origin); status != http.StatusOK || origin.Changed || len(origin.Inputs) != 1 {
		t.Fatalf("status %d, %+v", status, origin)
	}
	if _, err := l.drive.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpPut, ID: source.ID, Base: source.Rev, Content: &api.Content{Size: 2, Inline: []byte("2\n")}},
	}}); err != nil {
		t.Fatal(err)
	}
	if status := l.get(l.owner, report, &origin); status != http.StatusOK || !origin.Changed || origin.Inputs[0].State != history.Changed {
		t.Fatalf("status %d, %+v", status, origin)
	}
	if status := l.get(l.owner, report+"&rev=x", nil); status != http.StatusBadRequest {
		t.Fatalf("a bad rev answers %d", status)
	}
}

func TestLiveKeepsAShareForEachPerson(t *testing.T) {
	now := time.Now()
	l := &live{now: func() time.Time { return now }, drives: map[string]map[string]*Working{}}
	l.did("d", "bob", api.Actor{User: "usr_bob"})
	for i := range liveMost + 10 {
		now = now.Add(time.Millisecond)
		l.did("d", fmt.Sprint(i), api.Actor{User: "usr_ada"})
	}
	all := l.of("d")
	has := func(token string) bool {
		return slices.ContainsFunc(all, func(w Working) bool { return w.Token == token })
	}
	if len(all) != liveMost+1 || !has("bob") || has("0") || !has(fmt.Sprint(liveMost+9)) {
		t.Fatalf("%d agents are kept", len(all))
	}
}
