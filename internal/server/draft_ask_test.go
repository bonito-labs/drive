package server

import (
	"fmt"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

func (x *site) draftWithWork(a api.Account) (string, int64) {
	x.t.Helper()
	ctx := x.t.Context()
	draft, err := a.(api.Drafts).CreateDraft(ctx, x.drive.ID, api.DraftRequest{Name: "proposal"})
	x.must(err)
	d, err := a.Open(ctx, draft.ID)
	x.must(err)
	res, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: "proofs"}}})
	x.must(err)
	return draft.ID, res.Seq
}

func TestAskDraftFromConsole(t *testing.T) {
	x := open(t)
	cookie := x.browser()
	id, seq := x.draftWithWork(x.boss)
	ctx := t.Context()
	peer, err := x.s.Store.AddUser(ctx, api.User{Name: "Alex"})
	x.must(err)
	x.must(x.boss.SetMember(ctx, x.drive.ID, peer.ID, api.Viewer))
	asker := x.boss.(api.DraftAsker)
	if err := asker.AskDraft(ctx, id, api.AskRequest{Seq: seq}); api.CodeOf(err) != api.CodeInvalid {
		t.Fatalf("ask without another writer: got %v, want invalid", err)
	}
	x.must(x.boss.SetMember(ctx, x.drive.ID, peer.ID, api.Editor))
	path := "/v1/drives/" + id + "/ask"
	for _, body := range []string{
		"{}", `{"seq":null}`, `{"seq":"1"}`,
		fmt.Sprintf(`{"seq":%d,"round":null}`, seq),
		fmt.Sprintf(`{"seq":%d,"note":1}`, seq),
		fmt.Sprintf(`{"seq":%d,"round":0,"other":1}`, seq),
	} {
		if status, reply, _ := x.page("POST", path, body, cookie); status != 400 {
			t.Errorf("ask with %s: got %d %s, want 400", body, status, reply)
		}
	}
	if status, reply, _ := x.page("POST", path, fmt.Sprintf(`{"seq":%d}`, seq), cookie); status != 204 || reply != "" {
		t.Fatalf("ask: got %d %s, want 204 with no body", status, reply)
	}
	device, err := x.s.Store.Issue(ctx, peer.ID, api.TokenRequest{Kind: api.DeviceToken, Label: "desk"})
	x.must(err)
	reviewer := client.New(x.as(device.Secret)).(api.Drafts)
	review, err := reviewer.ReviewDraft(ctx, id)
	x.must(err)
	if review.Asked == nil || review.Asked.By.Kind != api.DeviceToken || review.Asked.By.User != review.Creator.User || review.Asked.Seq != seq {
		t.Fatalf("editor got request %+v for draft by %+v", review.Asked, review.Creator)
	}

	drafts := x.boss.(api.Drafts)
	x.must(drafts.DropDraft(ctx, id))
	x.must(drafts.ReopenDraft(ctx, id))
	reopened, err := drafts.ReviewDraft(ctx, id)
	x.must(err)
	if reopened.Asked != nil || reopened.Seq != seq || reopened.Round == review.Round {
		t.Fatalf("reopened draft: %+v, previous round %d", reopened.Draft, review.Round)
	}
	if err := asker.AskDraft(ctx, id, api.AskRequest{Seq: seq}); api.CodeOf(err) != api.CodeStale {
		t.Fatalf("old round: got %v, want stale", err)
	}
	x.must(asker.AskDraft(ctx, id, api.AskRequest{Seq: seq, Round: reopened.Round}))
	review, err = reviewer.ReviewDraft(ctx, id)
	x.must(err)
	if review.Asked == nil || review.Round != reopened.Round {
		t.Fatalf("request for round %d missing from %+v", reopened.Round, review.Draft)
	}
	x.must(x.boss.SetMember(ctx, x.drive.ID, peer.ID, api.Viewer))
	review, err = reviewer.ReviewDraft(ctx, id)
	x.must(err)
	all, err := reviewer.Drafts(ctx, x.drive.ID)
	x.must(err)
	if len(all) != 1 || all[0].Asked != nil || review.Asked != nil {
		t.Error("viewer should still see the draft without the request")
	}
}

func TestAskDraftAsAgent(t *testing.T) {
	x := open(t)
	ctx := t.Context()
	token, err := x.boss.CreateToken(ctx, api.TokenRequest{Kind: api.AgentToken, Label: "proofreader"})
	x.must(err)
	cfg := x.as(token.Secret)
	cfg.Session = "edit"
	agent := client.New(cfg)
	id, seq := x.draftWithWork(agent)
	if err := x.boss.(api.DraftAsker).AskDraft(ctx, id, api.AskRequest{Seq: seq}); api.CodeOf(err) != api.CodeForbidden {
		t.Fatalf("person asking for their agent: got %v, want forbidden", err)
	}
	asker := agent.(api.DraftAsker)
	if err := asker.AskDraft(ctx, id, api.AskRequest{Seq: seq - 1}); api.CodeOf(err) != api.CodeStale {
		t.Fatalf("old version: got %v, want stale", err)
	}
	x.must(asker.AskDraft(ctx, id, api.AskRequest{Seq: seq}))
	drafts := x.boss.(api.Drafts)
	review, err := drafts.ReviewDraft(ctx, id)
	x.must(err)
	ask := review.Asked
	if ask == nil || ask.By != review.Creator || ask.By.Kind != api.AgentToken || ask.By.Session != cfg.Session || ask.Seq != seq || ask.Time.IsZero() {
		t.Fatalf("owner got request %+v for draft by %+v", ask, review.Creator)
	}
	all, err := drafts.Drafts(ctx, x.drive.ID)
	x.must(err)
	if len(all) != 1 || all[0].Asked == nil || *all[0].Asked != *ask {
		t.Fatalf("list does not match review: %+v", all)
	}
	mine, err := agent.(api.Drafts).ReviewDraft(ctx, id)
	x.must(err)
	if mine.Asked != nil {
		t.Error("request visible to the agent")
	}
}
