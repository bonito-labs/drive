package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/connect"
)

func TestTheShellOfEveryAgentSentHereIsKnown(t *testing.T) {
	signs := map[string]string{"codex": "CODEX_SESSION_ID", "gemini": "GEMINI_CLI", "cursor": "CURSOR_AGENT", "claude": "CLAUDECODE"}
	for _, c := range connect.Clients() {
		if !c.InShell() {
			continue
		}
		env := Env{Getenv: func(name string) string {
			if name == signs[c.ID] {
				return "1"
			}
			return ""
		}}
		if got := agentsHere(env); len(got) != 1 || got[0] != c.ID {
			t.Errorf("%s is taken for %q", c.ID, got)
		}
	}
}

// The skill sends an agent without tools to the command line, which has the
// person's own access at hand.
func TestAnAgentsShellHasTheAgentsAccess(t *testing.T) {
	d := newDesk(t)
	if err := os.Mkdir(filepath.Join(d.vars["HOME"], ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	save := func(path string) {
		t.Helper()
		if _, err := d.drive.Commit(t.Context(), api.CommitRequest{Key: path, Ops: []api.Op{{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 1, Inline: []byte("x")}}}}); err != nil {
			t.Fatal(err)
		}
	}
	save("docs/a")
	save("private/b")
	d.vars["CLAUDECODE"] = "1"
	d.ok("ls", "private") // nobody connected it, so there are no limits to keep

	d.vars["CLAUDECODE"] = ""
	d.ok("rules", "add", "ask-first", "docs/")
	if r := d.ok("connect", "claude", "--yes", "--folder", "docs"); !strings.Contains(r.errOut, "This limits its Bonito tools, not what it does in a folder that shows the drive") {
		t.Fatalf("%+v", r)
	}
	d.ok("ls", "private")
	d.vars["CLAUDECODE"] = "1"
	d.ok("ls", "docs")
	d.fails("private", "ls", "private")
	d.fails("bonito connect claude", "ls", "--drive", "another")
	r := d.run("rm", "docs/a")
	if r.status != ExitHeld {
		t.Fatalf("%+v", r)
	}
	holds, err := d.drive.Holds(t.Context())
	if err != nil || len(holds) != 1 || holds[0].Actor.Label != "Claude Code" {
		t.Fatal(holds, err)
	}
	for _, args := range [][]string{{holds[0].ID, "--yes"}, {holds[0].ID, "--refuse"}, {"ABCD-EFGH", "--yes"}} {
		if r := d.run(append([]string{"approve"}, args...)...); r.status != ExitDenied || !strings.Contains(r.errOut, "A person has to do this") {
			t.Fatalf("%+v", r)
		}
	}
	if r := d.run("rules", "remove", "1"); r.status != ExitDenied {
		t.Fatalf("%+v", r)
	}
	// These would give the agent more than it was connected with.
	for _, line := range []string{
		"connect claude --yes", "connect sandbox", "disconnect claude --yes", "token create --label x", "token list", "open --print",
		"drive create x", "drive delete team --yes", "member list", "invite", "person list", "logout", "admin drives", "down",
		"relay-service metrics", "relay-connect --signup", "relay --host relay.example.com", "up --hosted", "serve -hosted=true", "up --relay=drive.json", "serve -relay drive.json",
	} {
		if r := d.run(strings.Fields(line)...); r.status != ExitDenied || !strings.Contains(r.errOut, "A person has to do this") {
			t.Errorf("%s: %+v", line, r)
		}
	}
	// One agent can run in the shell of another.
	d.vars["CODEX_SESSION_ID"] = "1"
	d.fails("private", "ls", "private")
	d.vars["CODEX_SESSION_ID"] = ""
	d.ok("connect")
	d.ok("connect", "--help")
	if r := d.ok("drive", "list"); !strings.Contains(r.out, "docs") {
		t.Errorf("%+v", r)
	}
	d.vars["CLAUDECODE"] = ""
	d.ok("approve", holds[0].ID, "--yes")
}

func TestAnAgentsShellShowsOnlyWhatItSees(t *testing.T) {
	d := newDesk(t)
	if err := os.Mkdir(filepath.Join(d.vars["HOME"], ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	put := func(path string) api.CommitRequest {
		return api.CommitRequest{Key: path, Ops: []api.Op{{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 1, Inline: []byte("x")}}}}
	}
	if _, err := d.drive.Commit(t.Context(), put("docs/a")); err != nil {
		t.Fatal(err)
	}
	d.ok("rules", "add", "ask-first", "**")
	d.ok("connect", "claude", "--yes", "--folder", "docs")
	secret := strings.TrimSpace(bonito(d.vars, "", "token", "create", "--label", "robot").out)
	robot, err := client.New(client.Config{URL: d.url, Token: secret}).Open(t.Context(), "team")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := robot.Commit(t.Context(), put("private/salary-of-ann.md")); api.CodeOf(err) != api.CodeHeld {
		t.Fatal(err)
	}
	c, err := config.Load(d.getenv)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []mountRecord{{Folder: "/people/ann", Drive: "team"}, {Folder: "/for-claude", Drive: "team", As: "claude"}} {
		r.Address, r.state = "127.0.0.1:1", filepath.Join(c.Dir(), mountsFolder, "of-"+r.As)
		if err := errors.Join(os.MkdirAll(r.state, 0o700), r.save()); err != nil {
			t.Fatal(err)
		}
	}
	show := func(args ...string) string { t.Helper(); return d.ok(args...).out }
	if got := show("approve") + show("status"); strings.Count(got, "change private") != 2 || !strings.Contains(got, "/people/ann") {
		t.Fatalf("a person sees all of it:\n%s", got)
	}
	d.vars["CLAUDECODE"] = "1"
	if r := d.run("put", "-", "docs/b"); r.status != ExitHeld {
		t.Fatalf("%+v", r)
	}
	if got := show("approve"); !strings.Contains(got, "wants to change docs/b") || strings.Contains(got, "private") {
		t.Errorf("approve in the shell of the agent:\n%s", got)
	}
	for _, args := range [][]string{{"status"}, {"status", "--json"}} {
		got := show(args...)
		if !strings.Contains(got, "docs/b") || !strings.Contains(got, "/for-claude") {
			t.Errorf("%v leaves out what the agent sees:\n%s", args, got)
		}
		for _, hidden := range []string{"private", "/people/ann", d.vars["BONITO_HOME"], "robot"} {
			if strings.Contains(got, hidden) {
				t.Errorf("%v shows %s:\n%s", args, hidden, got)
			}
		}
	}
}

// An agent can be connected under another name only, and its shell then has the
// limits of that connection.
func TestAnAgentsShellHasTheAccessOfItsNamedConnection(t *testing.T) {
	d := newDesk(t)
	if err := os.Mkdir(filepath.Join(d.vars["HOME"], ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"docs/a", "private/b"} {
		if _, err := d.drive.Commit(t.Context(), api.CommitRequest{Key: path, Ops: []api.Op{{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 1, Inline: []byte("x")}}}}); err != nil {
			t.Fatal(err)
		}
	}
	inShell := func(yes string) { d.vars["CLAUDECODE"] = yes }
	d.ok("connect", "claude", "--yes", "--name", "research", "--folder", "docs", "--read-only")
	d.ok("ls", "private")

	inShell("1")
	d.ok("ls", "docs")
	d.fails("private", "ls", "private")
	d.fails("bonito connect claude --name research", "ls", "--drive", "another")
	for _, args := range [][]string{{"rm", "docs/a"}, {"rm", "private/b"}, {"token", "create", "--label", "x"}, {"approve", "ABCD-EFGH", "--yes"}} {
		if r := d.run(args...); r.status == 0 {
			t.Errorf("%v went ahead in the shell of a read-only agent: %+v", args, r)
		}
	}

	// Nothing in the shell says which of two connections the agent is using.
	inShell("")
	d.ok("connect", "claude", "--yes", "--name", "second")
	inShell("1")
	d.fails("research, second", "ls", "private")
	d.fails("research, second", "token", "list")

	// The usual entry is still the one a shell goes by.
	inShell("")
	d.ok("connect", "claude", "--yes", "--folder", "private")
	inShell("1")
	d.ok("ls", "private")
	d.fails("docs", "ls", "docs")

	inShell("")
	for _, name := range []string{"bonito", "research", "second"} {
		d.ok("disconnect", "claude", "--yes", "--name", name)
	}
	inShell("1")
	d.ok("ls", "docs")
}
