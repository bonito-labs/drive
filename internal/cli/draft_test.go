package cli

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/config"
)

// at puts text at a path of a drive or draft, replacing what is there.
func (d *desk) at(drive, path, text string) {
	d.t.Helper()
	if r := bonito(d.vars, text, "put", "--drive", drive, "--replace", "-", path); r.status != 0 {
		d.t.Fatalf("%+v", r)
	}
}

func (d *desk) reads(drive, path, want string) {
	d.t.Helper()
	if r := d.ok("cat", "--drive", drive, path); r.out != want {
		d.t.Fatalf("%s in %s: %q, want %q", path, drive, r.out, want)
	}
}

// exits runs a command that should end with a status and say something.
func (d *desk) exits(status int, want string, args ...string) result {
	d.t.Helper()
	r := d.run(args...)
	if r.status != status || !strings.Contains(r.out+r.errOut, want) {
		d.t.Fatalf("%v: want %d with %q, got %+v", args, status, want, r)
	}
	return r
}

func TestDraftCommands(t *testing.T) {
	d := newDesk(t)
	d.at("team", "docs/plan.md", "one\n\ntwo\n\nthree\n")
	d.at("team", "docs/old.txt", "old\n")
	d.exits(0, "Made the draft clean up of team", "draft", "new", "clean up")
	d.exits(ExitConflict, "already a draft", "draft", "new", "clean up")

	d.at("team/clean up", "docs/plan.md", "ONE\n\ntwo\n\nthree\n")
	d.at("team/clean up", "docs/new.txt", "new\n")
	d.ok("mv", "--drive", "team/clean up", "docs/old.txt", "archive/old.txt")
	d.reads("team", "docs/plan.md", "one\n\ntwo\n\nthree\n")
	d.at("team", "docs/plan.md", "one\n\ntwo\n\nTHREE\n")

	r := d.exits(0, "1 newer commit", "draft", "show", "clean up")
	for _, want := range []string{"clean up, made by Ada", "4 changes", "folder    archive/", "moved     docs/old.txt -> archive/old.txt", "new       docs/new.txt", "edited    docs/plan.md"} {
		if !strings.Contains(r.out, want) {
			t.Errorf("no %q in\n%s", want, r.out)
		}
	}
	r = d.ok("draft", "show", "--diff", "team/clean up")
	for _, want := range []string{"-one\n+ONE\n", "archive/old.txt: Moved from docs/old.txt.", "+new\n"} {
		if !strings.Contains(r.out, want) {
			t.Errorf("no %q in\n%s", want, r.out)
		}
	}
	d.exits(0, "4 changes", "draft", "list")
	d.exits(ExitFailed, "add --yes", "draft", "accept", "clean up")
	d.exits(ExitNotFound, "Nothing at docs/none.txt", "draft", "accept", "clean up", "docs/none.txt", "--yes")
	d.exits(0, "Accepted 1 change in commit", "draft", "accept", "clean up", "docs/plan.md", "--yes", "-m", "first part")
	d.reads("team", "docs/plan.md", "ONE\n\ntwo\n\nTHREE\n")
	d.fails("nothing", "cat", "--drive", "team", "docs/new.txt")

	r = d.exits(0, "Accepted 3 changes", "draft", "accept", "clean up", "--yes")
	d.reads("team", "archive/old.txt", "old\n")
	d.exits(0, "draft clean up", "history", "--drive", "team")
	seq := regexp.MustCompile(`bonito undo (\d+)`).FindStringSubmatch(r.out)[1]
	d.ok("undo", "--drive", "team", "--yes", seq)
	d.reads("team", "docs/old.txt", "old\n")
	d.fails("nothing", "cat", "--drive", "team", "docs/new.txt")
	d.reads("team", "docs/plan.md", "ONE\n\ntwo\n\nTHREE\n")

	d.exits(0, "up to commit", "draft", "update", "clean up")
	d.exits(0, "0 changes", "draft", "show", "clean up")
	d.at("team", "docs/plan.md", "drive\n")
	d.at("team/clean up", "docs/plan.md", "draft\n")
	d.exits(ExitConflict, "conflict  docs/plan.md", "draft", "update", "clean up")
	d.exits(ExitConflict, "stay in the draft", "draft", "accept", "clean up", "--yes")
	d.reads("team", "docs/plan.md", "drive\n")

	d.exits(0, "To bring it back", "draft", "drop", "clean up")
	d.exits(ExitNotFound, "no draft called", "draft", "show", "clean up")
	d.exits(0, "clean up", "draft", "list", "--dropped")
	d.exits(0, "is back", "draft", "reopen", "clean up")
	d.reads("team/clean up", "docs/plan.md", "draft\n")
	d.exits(ExitNotFound, "no draft x of a drive nope", "ls", "--drive", "nope/x")
	d.exits(ExitUsage, "say which draft", "draft", "show")
}

// One way to name a draft works in every command.
func TestNamesOfADraft(t *testing.T) {
	d := newDesk(t)
	d.at("team", "docs/a.txt", "one\n")
	made := d.ok("draft", "new", "my draft")
	if !strings.Contains(made.out, "--drive 'team/my draft'") || strings.Contains(made.out, "bonito mount 'team/my draft'") != canMount {
		t.Fatalf("%+v", made)
	}
	id := regexp.MustCompile(`dft_\w+`).FindString(made.out)
	env := Env{Getenv: d.getenv}
	token := func(name string, more ...string) {
		t.Helper()
		r := bonito(d.vars, "", append([]string{"token", "create", "--label", "robot", "--drive", name}, more...)...)
		if r.status != 0 || !strings.Contains(r.errOut, "can use the draft my draft") {
			t.Fatalf("%+v", r)
		}
	}
	for i, name := range []string{"team/my draft", "local/team/my draft", "team/MY DRAFT", id, "local/" + id} {
		d.at(name, "docs/a.txt", name+"\n")
		d.reads("team/my draft", "docs/a.txt", name+"\n")
		d.reads("team", "docs/a.txt", "one\n")
		d.exits(0, "a.txt", "ls", "--drive", name, "docs")
		d.exits(0, name, "grep", "--drive", name, name)
		d.exits(0, "docs/a.txt", "history", "--drive", name)
		d.exits(0, "edited    docs/a.txt", "draft", "show", name)
		d.exits(0, "edited    docs/a.txt", "draft", "show", "--drive", name)
		r, err := planMount(t.Context(), env, name, "")
		if err != nil || r.DriveID != id || r.Server != "local" || i < 2 && (r.Drive != "team/my draft" || filepath.Base(r.Folder) != "team-my draft") {
			t.Fatalf("%s: %+v %v", name, r, err)
		}
		token(name)
		d.exits(0, "read the draft my draft", "connect", "claude", "--drive", name, "--read-only", "--dry-run")
		d.vars["BONITO_DRIVE"] = name
		d.exits(0, name, "cat", "docs/a.txt")
		delete(d.vars, "BONITO_DRIVE")
	}
	token("local/team/my draft", "--server", "local")
	d.ok("connect", "claude", "--drive", "team/my draft", "--yes")
	d.ask("claude", "write", map[string]any{"path": "docs/new.txt", "content": "by the agent"})
	d.reads(id, "docs/new.txt", "by the agent")
	d.fails("nothing", "cat", "--drive", "team", "docs/new.txt")

	d.exits(ExitNotFound, "no draft none of a drive team", "ls", "--drive", "team/none")
	for _, args := range [][]string{{"drive", "delete", "team/my draft", "--yes"}, {"drive", "rename", "team/my draft", "x"}, {"member", "list", "--drive", "team/my draft"}, {"member", "set", "--drive", "team/my draft", "ada", "viewer"}} {
		d.fails("draft", args...)
	}

	// With a server of the same name, that one comes first.
	if err := config.Update(d.getenv, func(c *config.Config) error {
		s := c.Servers[0]
		s.Name = "team"
		c.Set(s)
		c.Default = "local/team"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	made = d.exits(0, "--drive local/team/second", "draft", "new", "second")
	d.exits(0, "0 changes", "draft", "show", "local/team/second")
}

func TestUndoInADraft(t *testing.T) {
	d := newDesk(t)
	d.at("team", "a.txt", "a\n")
	d.ok("draft", "new", "x")
	d.at("team/x", "b.txt", "b\n")
	d.at("team", "c.txt", "c\n")
	d.ok("draft", "update", "x")
	d.exits(ExitFailed, "not in this draft", "undo", "--drive", "team/x", "--yes", "1")
	d.exits(ExitFailed, "not in this draft", "undo", "--drive", "team/x", "--yes", "3")
	d.exits(0, "b.txt", "undo", "--drive", "team/x", "--by", "Ada", "--since", "1h", "--yes")
	if r := d.ok("ls", "--drive", "team/x"); r.out != "a.txt\nc.txt\n" {
		t.Fatalf("%q", r.out)
	}
	d.exits(0, "0 changes", "draft", "show", "x")
}

// An agent with a token for only a draft works in it and cannot touch the drive.
func TestTokenForADraft(t *testing.T) {
	d := newDesk(t)
	d.at("team", "a.txt", "one\n")
	d.ok("draft", "new", "x")
	made := bonito(d.vars, "", "token", "create", "--label", "robot", "--drive", "team/x")
	if made.status != 0 {
		t.Fatalf("%+v", made)
	}
	home := filepath.Join(t.TempDir(), "agent")
	robot := &desk{t: t, vars: map[string]string{"HOME": home, "USERPROFILE": home, "BONITO_HOME": home, "BONITO_URL": d.url, "BONITO_TOKEN": strings.TrimSpace(made.out)}}
	if r := robot.ok("cat", "a.txt"); r.out != "one\n" {
		t.Fatalf("%+v", r)
	}
	if r := bonito(robot.vars, "two\n", "put", "--replace", "-", "a.txt"); r.status != 0 {
		t.Fatalf("%+v", r)
	}
	robot.exits(0, "edited    a.txt", "draft", "show")
	robot.exits(0, "-one\n+two\n", "draft", "show", "--diff")
	robot.fails("", "cat", "--drive", "team", "a.txt")
	robot.fails("A person has to accept", "draft", "accept", "x", "--yes")
	robot.fails("drop it", "draft", "drop", "x")
	d.reads("team", "a.txt", "one\n")
	d.ok("draft", "accept", "x", "--yes")
	d.reads("team", "a.txt", "two\n")
	d.exits(0, "Ada (robot)", "history", "--drive", "team", "a.txt")

	d.ok("draft", "drop", "x")
	robot.fails("", "cat", "a.txt")
}
