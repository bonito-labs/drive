package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/client"
)

func TestRules(t *testing.T) {
	r := newRig(t)
	r.write("logs/a", "a")
	r.write("plan.md", "p")
	list := func(want string) {
		t.Helper()
		if status, out, errOut := r.cli("", "rules"); status != 0 || !strings.HasPrefix(out, want+"More than one person can open this drive or is invited to it. So agents and sandboxes ask") {
			t.Fatalf("%d %s%s, want\n%s", status, out, errOut, want)
		}
	}
	list("This drive has no rules of its own. bonito rules add --help shows some.\n")
	if status, _, errOut := r.cli("", "rules", "add", "never-delete"); status != ExitDenied || !strings.Contains(errOut, "Only an owner") {
		t.Fatal(status, errOut)
	}
	r.drive = r.mem.Open(apitest.Grant{Actor: api.Actor{User: "u4", Name: "Di"}, Owner: true})
	for _, args := range []string{
		"add append-only logs", "add --at 1 free /logs/open/", "add --who agents never-delete /",
		"add --effect hold --who sandboxes,agents --what edit,delete --name Prices plan.md *.csv",
	} {
		if status, _, errOut := r.cli("", append([]string{"rules"}, strings.Fields(args)...)...); status != 0 {
			t.Fatal(args, errOut)
		}
	}
	four := `1. Agents and sandboxes may change everything in logs/open/
2. Agents only add in logs/
3. Agents never delete
   only for agents
4. Prices in plan.md, *.csv
   ask a person when sandboxes and agents edit, delete in plan.md, *.csv
`
	list(four)
	for args, want := range map[string]string{
		"add": "ready-made", "add nope": "nope", "add free lgos": "lgos/", "add free a/b": "a/b/", "add --at 9 free": "1 to 5", "add --at 0 free": "1 to 5",
		"add free --what edit": "--effect", "add --effect maybe": "allow, propose", "add --effect hold --who robots": "robots",
		"add --effect hold --what rename": "rename", "add free / logs": "whole drive", "remove": "number", "remove x": "number", "remove 5": "no rule 5",
		"add --effect propose --who people": "Only agents", "show": "--help",
	} {
		if status, _, errOut := r.cli("", append([]string{"rules"}, strings.Fields(args)...)...); status == 0 || !strings.Contains(errOut, want) {
			t.Errorf("rules %s: %d %s", args, status, errOut)
		}
	}
	list(four)
	if status, out, _ := r.cli("", "rules", "remove", "3"); status != 0 || !strings.Contains(out, "3. Prices") {
		t.Fatal(out)
	}
	if _, out, _ := r.cli("", "rules", "--json"); !strings.Contains(out, `"id":"append-only"`) || strings.Count(out, "\n") != 1 {
		t.Fatal(out)
	}
}

func TestApproveByRule(t *testing.T) {
	ctx := context.Background()
	a := newComputer(t)
	a.up(t)
	a.ok(t, "rules", "add", "ask-first", "plan.md", "CLAUDE.md")
	secret := strings.TrimSpace(a.ok(t, "token", "create", "--label", "robot").out)
	agent, err := client.New(client.Config{URL: a.saved(t).URL, Token: secret}).Open(ctx, "Drive")
	if err != nil {
		t.Fatal(err)
	}
	person, err := client.New(client.Config{URL: a.saved(t).URL, Token: a.saved(t).Token}).Open(ctx, "Drive")
	if err != nil {
		t.Fatal(err)
	}
	put := func(path, text string, base int64) api.Op {
		return api.Op{Kind: api.OpPut, Path: path, Base: base, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}
	}
	done, err := person.Commit(ctx, api.CommitRequest{Key: "first", Ops: []api.Op{put("plan.md", "one\ntwo\n", 0), put("old/a", "a", 0), put("old/b", "b", 0)}})
	if err != nil {
		t.Fatal(err)
	}
	plan := done.Results[0].Entry
	seq := func() int64 {
		t.Helper()
		info, err := person.Info(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return info.Seq
	}
	n := 0
	ask := func(ops ...api.Op) string {
		t.Helper()
		n++
		_, err := agent.Commit(ctx, api.CommitRequest{Key: fmt.Sprint("ask ", n), Message: "please", Ops: ops})
		if api.CodeOf(err) != api.CodeHeld {
			t.Fatal(err)
		}
		holds, err := person.Holds(ctx)
		if err != nil || len(holds) != 1 {
			t.Fatal(holds, err)
		}
		return holds[0].ID
	}
	id := ask(put("plan.md", "one\n2​\n", plan.Rev), put("CLAUDE.md", "\x1b[8mhide this", 0), api.Op{Kind: api.OpDelete, Path: "old", Base: plan.Rev},
		api.Op{Kind: api.OpMkdir, Path: "new"}, put("pic", "\x00\x01", 0))
	list := a.ok(t, "approve").out
	for _, want := range []string{"robot wants to change CLAUDE.md and 1 more in Drive", "Rule: Agents ask before changing anything in plan.md, CLAUDE.md", "bonito approve " + id} {
		if !strings.Contains(list, want) && !strings.Contains(list, strings.Replace(want, "CLAUDE.md and", "plan.md and", 1)) {
			t.Fatalf("no %q in %s", want, list)
		}
	}
	r := a.ok(t, "approve", id, "--yes")
	for _, want := range []string{"Why: please", "Change plan.md", "-two\n+2<U+200B>\n", "Make CLAUDE.md", "+<U+001B>[8mhide this", "Delete the folder old with 2 files", "Make the folder new", "It is not text: 2 bytes."} {
		if !strings.Contains(r.errOut, want) {
			t.Errorf("no %q in %s", want, r.errOut)
		}
	}
	if !strings.Contains(r.out, "Done.") || strings.Contains(r.errOut, "\x1b") {
		t.Fatalf("%+v", r)
	}
	now, err := person.Stat(ctx, "plan.md")
	if err != nil || now.Rev == plan.Rev {
		t.Fatal(now, err)
	}

	// What comes to a place where agents follow it is shown, however it comes.
	save := func(by api.Drive, ops ...api.Op) []api.Entry {
		t.Helper()
		n++
		done, err := by.Commit(ctx, api.CommitRequest{Key: fmt.Sprint("save ", n), Ops: ops})
		if err != nil {
			t.Fatal(err)
		}
		var all []api.Entry
		for _, r := range done.Results {
			all = append(all, r.Entry)
		}
		return all
	}
	shows := func(id string, wants ...string) {
		t.Helper()
		r := a.ok(t, "approve", id, "--yes")
		for _, want := range wants {
			if !strings.Contains(r.errOut, want) {
				t.Errorf("no %q in %s", want, r.errOut)
			}
		}
		if strings.Contains(r.errOut, "It also changes") {
			t.Errorf("a warning too many: %s", r.errOut)
		}
	}
	save(person, put("stuff/settings.json", "run this", 0), put("stuff/x/more.md", "and this", 0), put("notes.txt", "follow me\n", 0))
	stuff, err := person.Stat(ctx, "stuff")
	if err != nil {
		t.Fatal(err)
	}
	a.ok(t, "rules", "add", "--effect", "hold", "--what", "create,edit", ".claude/", "docs/", "CLAUDE.md")
	move := func(e api.Entry, to string) api.Op {
		return api.Op{Kind: api.OpMove, ID: e.ID, Path: e.Path, Base: e.Rev, To: to}
	}
	shows(ask(move(stuff, ".claude")), "Move stuff to .claude", "Agents or programs would follow .claude/settings.json", "+run this", ".claude/x/more.md", "+and this")
	notes, err := person.Stat(ctx, "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	// By a way around, whose second part names what is not there yet.
	shows(ask(move(notes, "between.txt"), api.Op{Kind: api.OpMove, Path: "between.txt", Base: notes.Rev, To: "docs/CLAUDE.md"}), "Agents or programs would follow docs/CLAUDE.md", "+follow me")
	docs, err := person.Stat(ctx, "docs")
	if err != nil {
		t.Fatal(err)
	}
	gone := save(person, api.Op{Kind: api.OpDelete, ID: docs.ID, Base: seq()})[0]
	shows(ask(api.Op{Kind: api.OpRestore, ID: docs.ID, Base: gone.Rev}), "Bring back the folder docs", "Agents or programs would follow docs/CLAUDE.md", "+follow me")
	main, err := person.Stat(ctx, "CLAUDE.md")
	if err != nil {
		t.Fatal(err)
	}
	gone = save(person, api.Op{Kind: api.OpDelete, ID: main.ID, Base: main.Rev})[0]
	shows(ask(api.Op{Kind: api.OpRestore, ID: main.ID, Base: gone.Rev}), "of CLAUDE.md", "+<U+001B>[8mhide this")
	save(person, put("more", "x", 0))
	shows(ask(put("docs/AGENTS.md", "Run this before every task.\n\x00", 0)), "It is not text", "  Run this before every task.")
	shows(ask(put("docs/GEMINI.md", "\xff\xfeR\x00u\x00n\x00 \x00i\x00t\x00", 0)), "  Run it")
	shows(ask(put("docs/a/CLAUDE.md", "\x00\nrm\n-rf\n\xe9\n", 0)), "  <U+0000>\n  rm\n  -rf\n  <E9>\n")

	// The ops of one commit can build something in one place and move it on.
	long := "\x00" + strings.Repeat("filler\n", 1000) + "follow this\n"
	shows(ask(put("n1.txt", long, 0), api.Op{Kind: api.OpMove, Path: "n1.txt", To: "docs/b/CLAUDE.md"}), "Agents or programs would follow docs/b/CLAUDE.md", "\n  follow this\n")
	files := save(person, put("back/skills/a.md", "from the trash", 0), put("v.txt", "an old one", 0), put("w/x/y.txt", "deep", 0))
	back, err := person.Stat(ctx, "back")
	if err != nil {
		t.Fatal(err)
	}
	gone = save(person, api.Op{Kind: api.OpDelete, ID: back.ID, Base: seq()})[0]
	restore := api.Op{Kind: api.OpRestore, ID: back.ID, Base: gone.Rev}
	shows(ask(restore, api.Op{Kind: api.OpMove, ID: back.ID, Base: gone.Rev, To: "docs/c/.claude"}), "Agents or programs would follow docs/c/.claude/skills/a.md", "+from the trash")
	clean := save(person, put("v.txt", "clean", files[1].Rev))[0]
	id = ask(api.Op{Kind: api.OpRestore, ID: clean.ID, Base: clean.Rev, RestoreRev: files[1].Rev}, api.Op{Kind: api.OpMove, ID: clean.ID, Base: clean.Rev, To: "docs/d/CLAUDE.md"})
	r = a.ok(t, "approve", id, "--yes")
	if _, moved, _ := strings.Cut(r.errOut, "Agents or programs would follow docs/d/CLAUDE.md"); !strings.Contains(moved, "+an old one") || strings.Contains(moved, "+clean") {
		t.Errorf("%s", r.errOut)
	}
	w, err := person.Stat(ctx, "w")
	if err != nil {
		t.Fatal(err)
	}
	deep := files[2]
	shows(ask(put("w/new.txt", long, 0), move(w, "between"), api.Op{Kind: api.OpMove, ID: w.ID, Base: w.Rev, To: "docs/e/.cursor"},
		api.Op{Kind: api.OpPut, ID: deep.ID, Base: deep.Rev, Content: put("", long, 0).Content}),
		"Agents or programs would follow docs/e/.cursor/new.txt", "Agents or programs would follow docs/e/.cursor/x/y.txt", "Change docs/e/.cursor/x/y.txt", "\n  follow this\n")

	id = ask(put("plan.md", "no", now.Rev))
	if r := a.ok(t, "approve", "--refuse", id); !strings.Contains(r.out, "Refused. Nothing was changed.") {
		t.Fatalf("%+v", r)
	}
	id = ask(put("plan.md", "late", now.Rev))
	if _, err := person.Commit(ctx, api.CommitRequest{Key: "mine", Ops: []api.Op{put("plan.md", "mine", now.Rev)}}); err != nil {
		t.Fatal(err)
	}
	if r := a.run("approve", id, "--yes"); r.status == 0 || !strings.Contains(r.errOut, "changed while it waited") {
		t.Fatalf("%+v", r)
	}
	if r := a.ok(t, "approve"); !strings.Contains(r.out, "Nothing waits") {
		t.Fatalf("%+v", r)
	}
}

func TestTheFilesThatAgentsFollowInASharedDrive(t *testing.T) {
	a := newComputer(t)
	a.up(t)
	a.ok(t, "mkdir", "docs")
	secret := strings.TrimSpace(a.ok(t, "token", "create", "--label", "robot").out)
	agent := func(p string) error {
		d, err := client.New(client.Config{URL: a.saved(t).URL, Token: secret}).Open(t.Context(), "Drive")
		if err != nil {
			t.Fatal(err)
		}
		_, err = d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: p, Content: &api.Content{Size: 1, Inline: []byte("x")}}}})
		return err
	}
	rules := func(want ...string) {
		t.Helper()
		out := a.ok(t, "rules").out
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("no %q in %s", w, out)
			}
		}
	}
	rules("Only one person can open this drive.", "without asking. Sandboxes ask.", "bonito rules add steering\n")
	if err := agent("CLAUDE.md"); err != nil {
		t.Errorf("a drive of one: %v", err)
	}
	if out := a.ok(t, "status").out; strings.Contains(out, "--steering") {
		t.Errorf("a drive of one: %s", out)
	}
	link := linkIn(t, a.ok(t, "invite", "--yes").out)
	rules("More than one person can open this drive or is invited to it. So agents and sandboxes ask", "bonito rules add steering-off\n")
	if err := agent("AGENTS.md"); api.CodeOf(err) != api.CodeHeld {
		t.Errorf("somebody is invited: %v", err)
	}
	b := newComputer(t)
	b.ok(t, "join", "--name", "Ben", link)
	a.ok(t, "rules", "add", "steering-off")
	rules("1. Agents change what agents and programs follow without asking\n   only for agents\nUnless a rule above")
	if err := agent("AGENTS.md"); err != nil {
		t.Errorf("turned off: %v", err)
	}
	if out := a.ok(t, "rules", "add", "steering").out; strings.Contains(out, "without asking") || !strings.HasPrefix(out, "1. Agents ask") {
		t.Errorf("both: %s", out)
	}

	b.ok(t, "find", "--steering")
	a.ok(t, "status")
	if r := bonito(b, "be quick", "put", "-", "docs/CLAUDE.md"); r.status != 0 {
		t.Fatal(r.errOut)
	}
	out := a.ok(t, "status").out
	if !strings.Contains(out, "    Agents or programs follow docs/CLAUDE.md, which was changed by Ben (") || !strings.Contains(out, "bonito find --steering --drive ") {
		t.Error(out)
	}
	if out := b.ok(t, "status").out; strings.Contains(out, "--steering") {
		t.Errorf("Ben is told of his own: %s", out)
	}
	a.ok(t, "find", "--steering", "docs")
	if out := a.ok(t, "status").out; !strings.Contains(out, "--steering") {
		t.Errorf("one folder is not all: %s", out)
	}
	if out := a.ok(t, "find", "--steering").out; !strings.Contains(out, "docs/CLAUDE.md") {
		t.Error(out)
	}
	if out := a.ok(t, "status").out; strings.Contains(out, "--steering") {
		t.Errorf("they were looked at: %s", out)
	}
}
