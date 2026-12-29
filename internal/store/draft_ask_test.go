package store

import (
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestDraftAskForOneVersion(t *testing.T) {
	c := &clock{at: time.Now().UTC().Round(0)}
	dir := t.TempDir()
	s, owner, drive := owned(t, dir, c.now)
	defer func() { s.Close() }()
	agent, _ := made(t, owner, "proofreader", api.AgentToken)
	d, draft := drafted(t, agent, drive, "revision")
	asker, ok := any(agent).(api.DraftAsker)
	if !ok {
		t.Fatal("draft creators cannot ask for review")
	}
	if err := asker.AskDraft(bg, d.ID, api.AskRequest{Seq: d.Seq}); api.CodeOf(err) != api.CodeInvalid {
		t.Fatalf("empty draft: %v", err)
	}
	edit := save(t, draft, "report", 0, send(t, draft, []byte("first")))
	req := api.AskRequest{Seq: edit.Rev}
	wait := drive.(*Drive).HoldsChanged()
	for _, seq := range []int64{edit.Rev - 1, edit.Rev + 1} {
		if err := asker.AskDraft(bg, d.ID, api.AskRequest{Seq: seq}); api.CodeOf(err) != api.CodeStale {
			t.Fatalf("wrong version %d: %v", seq, err)
		}
	}
	select {
	case <-wait:
		t.Fatal("a rejected request woke reviewers")
	default:
	}
	if err := asker.AskDraft(bg, d.ID, req); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wait:
	default:
		t.Fatal("no notice for the parent drive")
	}
	when := c.now()
	c.add(time.Minute)
	wait = drive.(*Drive).HoldsChanged()
	if err := asker.AskDraft(bg, d.ID, req); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wait:
		t.Fatal("retry woke reviewers twice")
	default:
	}
	check := func() {
		t.Helper()
		r, err := owner.ReviewDraft(bg, d.ID)
		if err != nil || r.Seq != req.Seq || r.Creator != d.Creator || r.Asked == nil || r.Asked.By != d.Creator || r.Asked.Seq != r.Seq || !r.Asked.Time.Equal(when) {
			t.Fatalf("review: %+v, asked %+v, %v", r.Draft, r.Asked, err)
		}
		all, err := owner.Drafts(bg, d.Drive)
		if err != nil || len(all) != 1 || all[0].Asked == nil || *all[0].Asked != *r.Asked {
			t.Fatalf("list: %+v, %v", all, err)
		}
	}
	check()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = open(t, dir)
	owner = &Account{s: s, token: owner.token}
	check()
}

func TestDraftAskAfterPartialAcceptAndReopen(t *testing.T) {
	s, owner, drive := owned(t, t.TempDir(), time.Now)
	defer s.Close()
	agent, _ := made(t, owner, "proofreader", api.AgentToken)
	d, draft := drafted(t, agent, drive, "revision")
	first := save(t, draft, "first", 0, send(t, draft, []byte("A")))
	second := save(t, draft, "second", 0, send(t, draft, []byte("B")))
	req := api.AskRequest{Seq: second.Rev}
	ask := func() {
		t.Helper()
		if err := agent.AskDraft(bg, d.ID, req); err != nil {
			t.Fatal(err)
		}
	}
	next := func(changes int) {
		t.Helper()
		r, err := owner.ReviewDraft(bg, d.ID)
		if err != nil || r.Seq != req.Seq || r.Round <= req.Round || r.Asked != nil || len(r.Changed) != changes {
			t.Fatalf("expected %d remaining changes and a fresh round, got %+v, %v", changes, r.Draft, err)
		}
		if err := agent.AskDraft(bg, d.ID, req); api.CodeOf(err) != api.CodeStale {
			t.Fatalf("retry of an old review: %v", err)
		}
		req.Round = r.Round
	}
	ask()
	if _, err := owner.AcceptDraft(bg, d.ID, api.AcceptRequest{Key: api.NewKey(), Seq: req.Seq, Only: []string{first.ID}}); err != nil {
		t.Fatal(err)
	}
	next(1)
	ask()
	if err := owner.DropDraft(bg, d.ID); err != nil {
		t.Fatal(err)
	}
	if err := agent.AskDraft(bg, d.ID, req); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("dropped draft: %v", err)
	}
	if err := owner.ReopenDraft(bg, d.ID); err != nil {
		t.Fatal(err)
	}
	next(1)
	ask()
	r, err := owner.ReviewDraft(bg, d.ID)
	if err != nil || r.Asked == nil {
		t.Fatalf("new request: %+v, %v", r.Draft, err)
	}
	if _, err := owner.AcceptDraft(bg, d.ID, api.AcceptRequest{Key: api.NewKey(), Seq: r.Seq, Base: r.Base}); err != nil {
		t.Fatal(err)
	}
	next(0)
}

func TestDraftAskRequiresAnotherWriter(t *testing.T) {
	s, owner, drive := owned(t, t.TempDir(), time.Now)
	defer s.Close()
	d, draft := drafted(t, owner, drive, "proposal")
	edit := save(t, draft, "plan", 0, send(t, draft, []byte("start")))
	req := api.AskRequest{Seq: edit.Rev}
	secret, _ := s.sign(t, api.Actor{User: "usr_bob", Name: "Bob", Label: "work"}, api.DeviceToken)
	bob := s.signedIn(t, secret)
	agent, _ := made(t, owner, "assistant", api.AgentToken)
	role := func(role api.Role) {
		t.Helper()
		if err := owner.SetMember(bg, d.Drive, "usr_bob", role); err != nil {
			t.Fatal(err)
		}
	}
	role(api.Viewer)
	if err := owner.AskDraft(bg, d.ID, req); api.CodeOf(err) != api.CodeInvalid {
		t.Fatalf("no other writer: %v", err)
	}
	role(api.Editor)
	for _, other := range []*Account{bob, agent} {
		if err := other.AskDraft(bg, d.ID, req); api.CodeOf(err) != api.CodeForbidden {
			t.Fatalf("another actor asked for a review: %v", err)
		}
	}
	desktop, _ := made(t, owner, "desktop", api.DeviceToken)
	if err := desktop.AskDraft(bg, d.ID, req); err != nil {
		t.Fatal(err)
	}
	check := func(a *Account, visible bool) {
		t.Helper()
		r, err := a.ReviewDraft(bg, d.ID)
		if err != nil || (r.Asked != nil) != visible || visible && r.Asked.By.Label != "desktop" {
			t.Fatalf("review visibility %t: %+v %v", visible, r.Asked, err)
		}
		all, err := a.Drafts(bg, d.Drive)
		if err != nil || len(all) != 1 || (all[0].Asked != nil) != visible {
			t.Fatalf("list visibility %t: %+v %v", visible, all, err)
		}
	}
	check(bob, true)
	check(agent, false)
	role(api.Viewer)
	check(bob, false)
	if err := owner.AskDraft(bg, d.ID, req); err != nil {
		t.Fatalf("retry after reviewer left: %v", err)
	}
	check(owner, true)
}

func TestDraftAskAgentAndParentAccess(t *testing.T) {
	s, owner, drive := owned(t, t.TempDir(), time.Now)
	defer s.Close()
	many(t, drive, "docs", 1)
	many(t, drive, "other", 1)
	secret, _ := s.sign(t, api.Actor{User: "usr_bob", Name: "Bob"}, api.DeviceToken)
	bob := s.signedIn(t, secret)
	if err := owner.SetMember(bg, drive.(*Drive).id, "usr_bob", api.Editor); err != nil {
		t.Fatal(err)
	}
	root, _ := made(t, bob, "proofreader", api.AgentToken)
	other, _ := made(t, bob, "proofreader", api.AgentToken)
	d, err := root.CreateDraft(bg, drive.(*Drive).id, api.DraftRequest{Name: "draft", Folder: "docs"})
	if err != nil {
		t.Fatal(err)
	}
	on, err := root.Open(bg, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	req := api.AskRequest{Seq: save(t, on, "docs/new", 0, send(t, on, []byte("a"))).Rev}
	child := func(grants ...api.Grant) *Account {
		t.Helper()
		token, err := root.CreateToken(bg, api.TokenRequest{Label: "subtask", Kind: api.SandboxToken, Grants: grants})
		if err != nil {
			t.Fatal(err)
		}
		a, err := s.Account(token.Secret, "section")
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	only := api.Grant{Drive: d.ID, Write: true}
	narrow := child(api.Grant{Drive: d.Drive, Folder: "docs", Write: true})
	direct := child(only)
	for _, a := range []*Account{bob, other, direct, child(only, api.Grant{Drive: d.Drive})} {
		if err := a.AskDraft(bg, d.ID, req); api.CodeOf(err) != api.CodeForbidden {
			t.Fatalf("wrong creator or insufficient access: %v", err)
		}
	}
	outside := child(only, api.Grant{Drive: d.Drive, Folder: "other", Write: true})
	if err := outside.AskDraft(bg, d.ID, req); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("draft outside parent grant: %v", err)
	}
	if err := narrow.AskDraft(bg, d.ID, req); err != nil {
		t.Fatal(err)
	}
	r, err := owner.ReviewDraft(bg, d.ID)
	if err != nil || r.Asked == nil || r.Asked.By.Kind != api.SandboxToken || r.Asked.By.Session != "section" || r.Asked.By.User != "usr_bob" {
		t.Fatalf("wrong author: %+v %v", r.Asked, err)
	}
	for _, a := range []*Account{narrow, direct, root, other} {
		if r, err := a.ReviewDraft(bg, d.ID); err != nil || r.Asked != nil {
			t.Fatalf("request visible to an agent: %+v %v", r.Asked, err)
		}
	}
	if err := owner.SetMember(bg, d.Drive, "usr_bob", api.Viewer); err != nil {
		t.Fatal(err)
	}
	if err := root.AskDraft(bg, d.ID, req); api.CodeOf(err) != api.CodeForbidden {
		t.Fatalf("former writer: %v", err)
	}
	if r, err := owner.ReviewDraft(bg, d.ID); err != nil || r.Asked != nil {
		t.Fatalf("former writer still asking: %+v %v", r.Asked, err)
	}
	if err := owner.RemoveMember(bg, d.Drive, "usr_bob"); err != nil {
		t.Fatal(err)
	}
	if all, err := owner.Drafts(bg, d.Drive); err != nil || len(all) != 1 || all[0].Asked != nil {
		t.Fatalf("former member still asking: %+v %v", all, err)
	}
	if err := root.AskDraft(bg, d.ID, req); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("removed member: %v", err)
	}
}

func TestDraftAskWhenParentCatchesUp(t *testing.T) {
	s, owner, drive := owned(t, t.TempDir(), time.Now)
	defer s.Close()
	base := save(t, drive, "report", 0, send(t, drive, []byte("base")))
	agent, _ := made(t, owner, "assistant", api.AgentToken)
	d, draft := drafted(t, agent, drive, "revision")
	save(t, draft, "notes", 0, send(t, draft, []byte("keep")))
	edit := save(t, draft, "report", base.Rev, send(t, draft, []byte("done")))
	req := api.AskRequest{Seq: edit.Rev}
	if err := agent.AskDraft(bg, d.ID, req); err != nil {
		t.Fatal(err)
	}
	if r, err := owner.UpdateDraft(bg, d.ID); err != nil || r.Asked == nil || r.Round != req.Round {
		t.Fatalf("unchanged draft: %+v %v", r.Draft, err)
	}
	save(t, drive, "report", base.Rev, send(t, drive, []byte("done")))
	wait := drive.(*Drive).HoldsChanged()
	r, err := owner.UpdateDraft(bg, d.ID)
	if err != nil || r.Seq != req.Seq || r.Round <= req.Round || r.Asked != nil || r.Changes != 1 {
		t.Fatalf("same text on both sides: %+v %v", r.Draft, err)
	}
	select {
	case <-wait:
	default:
		t.Fatal("reviewers missed the smaller change")
	}
	if err := agent.AskDraft(bg, d.ID, req); api.CodeOf(err) != api.CodeStale {
		t.Fatalf("asked for the wrong changes: %v", err)
	}
	req.Round = r.Round
	if err := agent.AskDraft(bg, d.ID, req); err != nil {
		t.Fatal(err)
	}
	save(t, drive, "summary", 0, send(t, drive, []byte("new")))
	if r, err := owner.UpdateDraft(bg, d.ID); err != nil || r.Seq <= req.Seq || r.Asked != nil {
		t.Fatalf("update brought in a file: %+v %v", r.Draft, err)
	}
}

func TestDraftAskWhileEditing(t *testing.T) {
	s, owner, drive := owned(t, t.TempDir(), time.Now)
	defer s.Close()
	agent, _ := made(t, owner, "assistant", api.AgentToken)
	d, draft := drafted(t, agent, drive, "revision")
	edit := save(t, draft, "report", 0, send(t, draft, []byte("first")))
	req := api.AskRequest{Seq: edit.Rev}
	if err := agent.AskDraft(bg, d.ID, req); err != nil {
		t.Fatal(err)
	}
	wait := drive.(*Drive).HoldsChanged()
	start := make(chan struct{})
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			<-start
			results <- agent.AskDraft(bg, d.ID, req)
		}()
	}
	close(start)
	next := save(t, draft, "report", edit.Rev, send(t, draft, []byte("second")))
	for range cap(results) {
		if err := <-results; err != nil && api.CodeOf(err) != api.CodeStale {
			t.Fatalf("request racing an edit: %v", err)
		}
	}
	select {
	case <-wait:
	default:
		t.Fatal("edit did not notify reviewers")
	}
	r, err := owner.ReviewDraft(bg, d.ID)
	if err != nil || r.Seq != next.Rev || r.Asked != nil {
		t.Fatalf("new work appeared as requested: %+v %v", r.Draft, err)
	}
	if err := agent.AskDraft(bg, d.ID, api.AskRequest{Seq: r.Seq, Round: r.Round}); err != nil {
		t.Fatal(err)
	}
}
