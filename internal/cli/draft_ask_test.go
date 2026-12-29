package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

func draftShown(t *testing.T, d *desk, name string) api.DraftReview {
	t.Helper()
	out := d.ok("draft", "show", name, "--json").out
	var r api.DraftReview
	r.Round = -1
	if err := json.Unmarshal([]byte(out), &r); err != nil || r.ID == "" || r.Seq <= 0 || r.Round < 0 {
		t.Errorf("draft show --json: id %q, seq %d, round %d (missing if -1), error %v", r.ID, r.Seq, r.Round, err)
	}
	return r
}

func TestDraftAskAsAgent(t *testing.T) {
	d := newDesk(t)
	d.at("team", "docs/plan.md", "original\n")
	info, err := d.drive.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	token, err := d.owner.CreateToken(t.Context(), api.TokenRequest{
		Label: "writer", Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Folder: "docs", Write: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	agent := &desk{t: t, vars: map[string]string{
		"HOME": home, "USERPROFILE": home, "BONITO_HOME": home, "BONITO_URL": d.url, "BONITO_TOKEN": token.Secret,
	}}
	agent.ok("draft", "new", "revise", "--drive", "team")
	agent.at("team/revise", "docs/plan.md", "proposal\n")
	d.at("team", "docs/new.md", "later\n")

	r := draftShown(t, agent, "team/revise")
	seq := fmt.Sprint(r.Seq)
	show := agent.ok("draft", "show", "team/revise")
	want := fmt.Sprintf("bonito draft ask %s --seq %d --round 0", r.ID, r.Seq)
	if r.Round != 0 || !strings.Contains(show.out+show.errOut, want) {
		t.Errorf("want %q in %+v", want, show)
	}
	out := agent.ok("draft", "ask", "--drive", "team/revise", "--seq", seq, "--round", "0", "--json").out
	var reply struct {
		ID    string
		Seq   int64
		Round *int64
		Asked bool
	}
	if err := json.Unmarshal([]byte(out), &reply); err != nil || reply.ID != r.ID || reply.Seq != r.Seq || reply.Round == nil || *reply.Round != 0 || !reply.Asked {
		t.Fatalf("wrong review receipt %s: %v", out, err)
	}
	d.exits(0, "review requested", "draft", "list")
	seen := draftShown(t, d, r.ID)
	if seen.Asked == nil || seen.Asked.By != r.Creator || seen.Asked.Seq != r.Seq || seen.Behind != 1 || seen.Changes != 1 {
		t.Fatalf("owner saw %+v, request %+v", seen.Draft, seen.Asked)
	}
	d.reads("team", "docs/plan.md", "original\n")

	d.ok("draft", "drop", r.ID)
	d.ok("draft", "reopen", r.ID)
	next := draftShown(t, d, r.ID)
	if next.Seq != r.Seq || next.Round <= 0 || next.Asked != nil {
		t.Fatalf("reopened draft: %+v", next.Draft)
	}
	agent.exits(ExitConflict, "draft changed", "draft", "ask", r.ID, "--seq", seq, "--round", "0")
	round := fmt.Sprint(next.Round)
	agent.ok("draft", "ask", r.ID, "--seq", seq, "--round", round)
	agent.at(r.ID, "docs/plan.md", "revised\n")
	agent.exits(ExitConflict, "draft changed", "draft", "ask", r.ID, "--seq", seq, "--round", round)
	if draftShown(t, d, r.ID).Asked != nil {
		t.Fatal("a stale request marked the new edit for review")
	}
}

func TestDraftAskRequiresVersionAndReviewer(t *testing.T) {
	d := newDesk(t)
	d.ok("draft", "new", "solo")
	d.at("team/solo", "plan.md", "proposal\n")
	r := draftShown(t, d, "solo")
	seq := fmt.Sprint(r.Seq)
	d.exits(ExitUsage, "--seq", "draft", "ask", "solo", "--round", "0")
	d.exits(ExitUsage, "--round", "draft", "ask", "solo", "--seq", seq)
	d.fails("Invite another editor or owner", "draft", "ask", "solo", "--seq", seq, "--round", "0")

	invite, err := d.owner.CreateInvite(t.Context(), "team", api.Editor, 0)
	if err != nil {
		t.Fatal(err)
	}
	link, err := client.ParseLink(invite.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Join(t.Context(), client.Config{URL: d.url}, link.Code, "Bea", "desk"); err != nil {
		t.Fatal(err)
	}
	d.exits(0, "Asked for a review of solo", "draft", "ask", "solo", "--seq", seq, "--round", "0")
	d.exits(0, "asked for a review", "draft", "show", "solo")
}
