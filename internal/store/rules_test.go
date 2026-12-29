package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func setRules(t *testing.T, d api.Drive, list ...api.Rule) {
	t.Helper()
	now, err := d.Rules(bg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetRules(bg, api.Rules{Rev: now.Rev, Rules: list}); err != nil {
		t.Fatal(err)
	}
}

func TestOneAgentCannotFillTheListOfWhatWaits(t *testing.T) {
	old := maxAsked
	maxAsked = 5
	defer func() { maxAsked = old }()
	now := time.Now()
	s, a, d := owned(t, t.TempDir(), func() time.Time { return now })
	defer s.Close()
	setRules(t, d, api.Rule{ID: "ask-first"})
	_, bot := agent(t, a, d, "", 0)
	_, other := agent(t, a, d, "", 0)
	ask := func(d api.Drive, name string) api.Code {
		return api.CodeOf(commitOps(d, put(name, text(name))))
	}
	for _, name := range []string{"1", "2", "3", "4", "5"} {
		if got := ask(bot, name); got != api.CodeHeld {
			t.Fatal(name, got)
		}
	}
	if err := commitOps(bot, put("6", text("6"))); api.CodeOf(err) != api.CodeFull || !strings.Contains(err.Error(), "5 changes that this agent asked for already wait") {
		t.Fatal("a sixth waits:", err)
	}
	if got := ask(bot, "5"); got != api.CodeHeld {
		t.Fatal("the same again:", got)
	}
	if got := ask(other, "7"); got != api.CodeHeld {
		t.Fatal("another agent:", got)
	}
	holds, err := d.Holds(bg)
	if err != nil || len(holds) != 6 {
		t.Fatal(len(holds), err)
	}
	// With equal timestamps the other agent's request can come first.
	mine, err := bot.Holds(bg)
	if err != nil || len(mine) != maxAsked {
		t.Fatal(len(mine), err)
	}
	if _, err := d.SettleHold(bg, mine[0].ID, false, ""); err != nil {
		t.Fatal(err)
	}
	if got := ask(bot, "8"); got != api.CodeHeld {
		t.Fatal("after one was decided:", got)
	}
	sound(t, s)
}

func TestWhatWaitsCountsFiles(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), time.Now)
	defer s.Close()
	setRules(t, d, api.Rule{ID: "ask-first"})
	_, bot := agent(t, a, d, "", 0)
	var ops []api.Op
	for i := range 30 {
		ops = append(ops, put(fmt.Sprintf("old/%02d/note.md", i), text("x")))
	}
	if err := commitOps(d, ops...); err != nil {
		t.Fatal(err)
	}
	old, err := d.Stat(bg, "old")
	if err != nil {
		t.Fatal(err)
	}
	for _, try := range []struct {
		name  string
		op    api.Op
		files int
		first string
	}{
		{"a folder that moves", api.Op{Kind: api.OpMove, ID: old.ID, Base: old.Rev, To: "new"}, 30, "old/00/note.md"},
		{"a file in new folders", put("far/down/here/a.md", text("a")), 1, "far/down/here/a.md"},
		{"only a folder", api.Op{Kind: api.OpMkdir, Path: "empty"}, 0, "empty"},
	} {
		if err := commitOps(bot, try.op); api.CodeOf(err) != api.CodeHeld {
			t.Fatal(try.name, err)
		}
		holds, err := bot.Holds(bg)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(holds, func(h api.Hold) bool { return h.Paths[0] == try.first })
		if i < 0 || holds[i].Files != try.files {
			t.Errorf("%s: %+v", try.name, holds)
		}
	}
	sound(t, s)
}

func TestRulesTellNothingOfOtherFolders(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	mine := save(t, d, "team/a", 0, text("a"))
	save(t, d, "team/b", 0, text("b"))
	save(t, d, "layoffs/list", 0, text("x"))
	setRules(t, d, api.Rule{ID: "never-delete", Where: []string{"layoffs/", "team/"}}, api.Rule{ID: "ask-first", Where: []string{"layoffs/", "b"}},
		api.Rule{ID: "read-only", Where: []string{"layoffs/"}})
	_, bot := agent(t, a, d, "team", 0)
	list, err := bot.Rules(bg)
	if err != nil || len(list.Rules) != 2 || strings.Join(list.Rules[0].Where, " ") != "team/" {
		t.Fatalf("%+v %v", list.Rules, err)
	}
	refused := commitOps(bot, api.Op{Kind: api.OpDelete, ID: mine.ID, Base: mine.Rev})
	if api.CodeOf(refused) != api.CodeForbidden || strings.Contains(refused.Error(), "layoffs") {
		t.Fatal(refused)
	}
	b, err := bot.Stat(bg, "team/b")
	if err != nil {
		t.Fatal(err)
	}
	op := put("team/b", text("new"))
	op.Base = b.Rev
	held := commitOps(bot, op)
	if api.CodeOf(held) != api.CodeHeld || strings.Contains(held.Error(), "layoffs") {
		t.Fatal(held)
	}
	holds, err := bot.Holds(bg)
	if err != nil || len(holds) != 1 || holds[0].Rule == nil || len(holds[0].Rule.Where) != 0 {
		t.Fatalf("%+v %v", holds, err)
	}
}

func TestRulesInADraft(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, _ := d.Info(bg)
	plan, law := save(t, d, "plan", 0, text("v1")), save(t, d, "law", 0, text("v1"))
	setRules(t, d, api.Rule{ID: "ask-first", Where: []string{"plan"}}, api.Rule{ID: "read-only", Where: []string{"law"}})
	draft, err := a.CreateDraft(bg, info.ID, api.DraftRequest{Name: "try"})
	if err != nil {
		t.Fatal(err)
	}
	made, err := a.CreateToken(bg, api.TokenRequest{Label: "bot", Kind: api.AgentToken, Grants: []api.Grant{{Drive: draft.ID, Write: true}}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Account(made.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	in, err := b.Open(bg, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	edit := func(e api.Entry) error {
		op := put(e.Path, text("v2"))
		op.Base = e.Rev
		return commitOps(in, op)
	}
	if err := edit(plan); err != nil {
		t.Fatal("what a draft changes waits anyway:", err)
	}
	if err := edit(law); api.CodeOf(err) != api.CodeForbidden {
		t.Fatal("refused in the drive but not in a draft:", err)
	}
	if list, err := in.Rules(bg); err != nil || len(list.Rules) != 2 {
		t.Fatal(list, err)
	}
	mine, err := a.Open(bg, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mine.SetRules(bg, api.Rules{Rev: 1}); api.CodeOf(err) != api.CodeForbidden {
		t.Fatal("a draft has no rules of its own:", err)
	}
	review, err := a.ReviewDraft(bg, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.AcceptDraft(bg, draft.ID, api.AcceptRequest{Key: "yes", Seq: review.Seq, Base: review.Base}); err != nil {
		t.Fatal(err)
	}
	reads(t, d, plan.ID, 0, []byte("v2"))
	sound(t, s)
}

// A person may take days to decide.
func TestWhatWaitsKeepsItsContent(t *testing.T) {
	now := time.Now()
	s, a, d := owned(t, t.TempDir(), func() time.Time { return now })
	defer s.Close()
	setRules(t, d, api.Rule{ID: "ask-first", Where: []string{"big"}})
	_, bot := agent(t, a, d, "", 24*time.Hour)
	data := noise(3 << 20)
	_, id := putAside(t, bot, put("big", send(t, bot, data)))
	now = now.Add(60 * 24 * time.Hour)
	if _, err := s.Clean(bg); err != nil {
		t.Fatal(err)
	}
	settle(t, d, id, api.HoldResult{Applied: 1})
	e, err := d.Stat(bg, "big")
	if err != nil {
		t.Fatal(err)
	}
	reads(t, d, e.ID, 0, data)
	sound(t, s)
}
