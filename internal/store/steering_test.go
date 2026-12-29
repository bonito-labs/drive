package store

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func note(p string) api.Op { return put(p, &api.Content{Size: 1, Inline: []byte("x")}) }

func TestAgentsAskInASharedDrive(t *testing.T) {
	s, ada, tick := timed(t)
	info, err := ada.CreateDrive(bg, "Work")
	must(t, err)
	d, err := ada.Open(bg, info.ID)
	must(t, err)
	_, bot := agent(t, ada, d, "", 0)
	_, below := agent(t, ada, d, "", 0)
	n := 0
	asks := func(when string, want bool) {
		t.Helper()
		n++
		for name, d := range map[string]api.Drive{"agent": bot, "another": below} {
			err := commitOps(d, note(fmt.Sprintf("%s%d/CLAUDE.md", name, n)))
			if (api.CodeOf(err) == api.CodeHeld) != want || !want && err != nil {
				t.Errorf("%s, %s: %v", when, name, err)
			}
		}
		must(t, commitOps(bot, note(fmt.Sprintf("notes%d.md", n))))
		must(t, commitOps(d, note(fmt.Sprintf("mine%d/CLAUDE.md", n))))
		list, err := bot.Rules(bg)
		must(t, err)
		if list.Shared != want && when != "turned off" || len(list.Always) != 1 || slices.Contains(list.Always[0].Who, api.AgentToken) != list.Shared {
			t.Errorf("%s: %+v", when, list)
		}
	}
	asks("a drive of one", false)
	invite, err := ada.CreateInvite(bg, info.ID, api.Viewer, time.Hour)
	must(t, err)
	asks("an open invitation", true)
	tick(2 * time.Hour)
	asks("after it ran out", false)
	if invite, err = ada.CreateInvite(bg, info.ID, api.Viewer, time.Hour); err != nil {
		t.Fatal(err)
	}
	_, joined, err := s.Join(bg, invite.URL, nil, "Ben", "ben's laptop")
	must(t, err)
	tick(2 * time.Hour)
	asks("two people", true)
	setRules(t, d, api.Rule{ID: "steering-off"})
	asks("turned off", false)
	setRules(t, d)
	asks("on again", true)
	me, err := s.signedIn(t, joined.Secret).Me(bg)
	must(t, err)
	must(t, ada.RemoveMember(bg, info.ID, me.User.ID))
	asks("alone again", false)
	setRules(t, d, api.Rule{ID: "steering"})
	n++
	if err := commitOps(bot, note("x/CLAUDE.md")); api.CodeOf(err) != api.CodeHeld {
		t.Errorf("turned on for a drive of one: %v", err)
	}
}

func TestSteeringNews(t *testing.T) {
	s, ada, _ := timed(t)
	info, err := ada.CreateDrive(bg, "Work")
	must(t, err)
	invite, err := ada.CreateInvite(bg, info.ID, api.Editor, time.Hour)
	must(t, err)
	_, joined, err := s.Join(bg, invite.URL, nil, "Ben", "ben's laptop")
	must(t, err)
	ben := s.signedIn(t, joined.Secret)
	mine, err := ada.Open(bg, info.ID)
	must(t, err)
	his, err := ben.Open(bg, info.ID)
	must(t, err)
	news := func(d api.Drive, want ...string) api.SteeringNews {
		t.Helper()
		got, err := d.(api.Steering).SteeringNews(bg)
		must(t, err)
		var paths []string
		for _, c := range got.Changes {
			paths = append(paths, c.Entry.Path)
		}
		if !slices.Equal(paths, want) {
			t.Fatalf("got %q, want %q", paths, want)
		}
		return got
	}
	do := func(d api.Drive, op api.Op) {
		t.Helper()
		if op.Kind != api.OpPut {
			e, err := mine.Stat(bg, op.Path)
			must(t, err)
			op.Base = e.Rev
		}
		must(t, commitOps(d, op))
	}
	do(his, note("CLAUDE.md"))
	news(mine) // it begins to count here
	news(his)
	do(his, note("a/.vscode/tasks.json"))
	do(his, note("a/notes.md"))
	do(mine, note("mine/AGENTS.md"))
	do(his, note("tools/run.sh"))
	got := news(mine, "a/.vscode/tasks.json")
	if a := got.Changes[0].Entry.Actor; a.Name != "Ben" || got.Changes[0].Time.IsZero() {
		t.Errorf("%+v", got.Changes[0])
	}
	news(his, "mine/AGENTS.md")
	do(his, api.Op{Kind: api.OpMove, Path: "tools", To: "tools2"})
	do(his, api.Op{Kind: api.OpMove, Path: "tools2", To: ".husky"})
	do(mine, api.Op{Kind: api.OpMove, Path: "a", To: "b"})
	got = news(mine, ".husky", "b/.vscode/tasks.json")
	if err := mine.(api.Steering).SawSteering(bg, got.Seq+1); api.CodeOf(err) != api.CodeStale {
		t.Errorf("saw what is still to come: %v", err)
	}
	must(t, mine.(api.Steering).SawSteering(bg, got.Seq))
	must(t, mine.(api.Steering).SawSteering(bg, 1))
	news(mine)

	do(his, note("old/x/CLAUDE.md"))
	do(his, note("old/plain.md"))
	do(his, api.Op{Kind: api.OpMove, Path: "old", To: "new"})
	got = news(mine, "new/x/CLAUDE.md")
	must(t, mine.(api.Steering).SawSteering(bg, got.Seq))
	do(his, api.Op{Kind: api.OpMove, Path: "new", To: "newer"}) // it was followed there too
	news(mine)
	e, err := mine.Stat(bg, "newer")
	must(t, err)
	seq, err := mine.Info(bg)
	must(t, err)
	must(t, commitOps(his, api.Op{Kind: api.OpDelete, ID: e.ID, Base: seq.Seq}))
	news(mine)
	page, err := mine.List(bg, api.ListOptions{Deleted: true})
	must(t, err)
	must(t, commitOps(his, api.Op{Kind: api.OpRestore, ID: e.ID, Base: page.Entries[0].Rev}))
	news(mine, "newer/x/CLAUDE.md")

	_, bot := agent(t, ada, mine, "", 0)
	if _, err := bot.(api.Steering).SteeringNews(bg); api.CodeOf(err) != api.CodeForbidden {
		t.Errorf("an agent asks: %v", err)
	}
	if err := bot.(api.Steering).SawSteering(bg, 1); api.CodeOf(err) != api.CodeForbidden {
		t.Errorf("an agent says that the person has seen them: %v", err)
	}
}
