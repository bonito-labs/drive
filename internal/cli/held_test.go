package cli

import (
	"bufio"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// The server says what a rule caught, also where the ops were not understood.
func TestApproveNamesWhatItDidNotShow(t *testing.T) {
	var b strings.Builder
	v := heldView{out: bufio.NewWriter(&b), told: []string{"a/Claude.md", "c/.claude/x/a.md", "d/.claude"}, left: []string{"old"}}
	v.missed([]string{"a/CLAUDE.md", "old/AGENTS.md", "notes.md", "c/.claude/x", "d/.claude", "d/.claude/b.md"})
	v.out.Flush()
	if got := b.String(); strings.Count(got, "It also changes") != 1 || !strings.Contains(got, "changes d/.claude/b.md, which is not shown") {
		t.Error(got)
	}
}

// A token whose delete waits is told what it may see of it and who decides, not
// that it sees every file or can decide.
func TestApproveOfAHeldDeleteByWhoAsked(t *testing.T) {
	c := newComputer(t)
	c.up(t)
	agent := maps.Clone(c)
	agent["BONITO_URL"] = c.saved(t).URL
	agent["BONITO_TOKEN"] = strings.TrimSpace(c.ok(t, "token", "create", "--label", "robot").out)
	var all []string
	for i := range 30 {
		p := fmt.Sprintf("d/%02d.txt", i)
		if r := bonito(c, "x", "put", "-", p); r.status != 0 {
			t.Fatal(r)
		}
		all = append(all, p)
	}
	held := agent.run("rm", "-r", "d")
	id := regexp.MustCompile(`hold_\w+`).FindString(held.errOut)
	if held.status != ExitHeld || !strings.Contains(held.errOut, "A person who may change this drive") {
		t.Fatalf("%+v", held)
	}

	list := agent.ok(t, "approve", "--list", id)
	if list.out != strings.Join(all[:api.HoldPaths], "\n")+"\n" || !strings.Contains(list.errOut, "These are 20 of the 30 files") || !strings.Contains(list.errOut, "Ask a person") {
		t.Errorf("--list: %+v", list)
	}
	for _, args := range [][]string{{"approve", id}, {"approve", id, "--yes"}} {
		r := agent.run(args...)
		if r.status != ExitDenied || !strings.Contains(r.errOut, "Only a person who may change this drive can decide this") ||
			!strings.Contains(r.errOut, "approve --list "+id) || strings.Contains(r.errOut, "add --yes") {
			t.Errorf("%q: %+v", args, r)
		}
	}
	if r := agent.ok(t, "approve"); !strings.Contains(r.out, "A person who may change this drive decides") {
		t.Errorf("approve: %+v", r)
	}
	if list := c.ok(t, "approve", "--list", id); strings.Count(list.out, "\n") != 30 || list.errOut != "" {
		t.Errorf("who decides: %+v", list)
	}
}
