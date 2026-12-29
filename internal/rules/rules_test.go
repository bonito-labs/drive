package rules_test

import (
	"errors"
	"math/rand/v2"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
	"github.com/bonito-labs/drive/internal/rules"
)

func set(t *testing.T, list ...api.Rule) *rules.Set {
	t.Helper()
	s, err := rules.Compile(list, false)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// effect is what a set does with a change; add says whether an edit only adds.
func effect(t *testing.T, s *rules.Set, who api.TokenKind, act api.Act, path string, add bool) api.Effect {
	t.Helper()
	r, err := s.Decide(who, act, path, func() (bool, error) { return add, nil })
	if err != nil {
		t.Fatal(err)
	}
	if r == nil {
		return api.RuleAllow
	}
	return r.Effect
}

func TestReadyRules(t *testing.T) {
	const dev, agent, box = api.DeviceToken, api.AgentToken, api.SandboxToken
	for id, want := range map[string]string{ // create, append, edit, delete
		"propose": "pppp", "ask-first": "hhhh", "append-only": "aarr", "never-delete": "aaar", "read-only": "rrrr", "free": "aaaa",
	} {
		s := set(t, api.Rule{ID: id, Where: []string{"in/"}})
		for _, who := range []api.TokenKind{dev, agent, box} {
			for _, path := range []string{"in/a.md", "in", "In/Deep/b", "other/in/a", "inn/a"} {
				got := ""
				for i, act := range []api.Act{api.ActCreate, api.ActEdit, api.ActEdit, api.ActDelete} {
					got += string(effect(t, s, who, act, path, i == 1))[:1]
				}
				w := want
				if who == dev || strings.HasPrefix(path, "other") || strings.HasPrefix(path, "inn") {
					w = "aaaa"
				}
				if got != w {
					t.Errorf("%s: %s in %s: %s, want %s", id, who, path, got, w)
				}
			}
		}
	}
}

func TestFirstRuleDecides(t *testing.T) {
	free := api.Rule{ID: "free", Where: []string{"notes/open/"}}
	add := api.Rule{ID: "append-only", Where: []string{"notes/"}}
	if got := effect(t, set(t, free, add), api.AgentToken, api.ActDelete, "notes/open/a", false); got != api.RuleAllow {
		t.Error(got)
	}
	if got := effect(t, set(t, add, free), api.AgentToken, api.ActDelete, "notes/open/a", false); got != api.RuleRefuse {
		t.Error(got)
	}
	// A rule that is not about this change lets the next one speak.
	if got := effect(t, set(t, add, api.Rule{ID: "ask-first"}), api.AgentToken, api.ActCreate, "notes/a", false); got != api.RuleHold {
		t.Error(got)
	}
	own := api.Rule{ID: rules.Own, Who: []api.TokenKind{api.DeviceToken}, What: []api.Act{api.ActAppend}, Where: []string{"*.log"}, Effect: api.RuleRefuse}
	s := set(t, own)
	if effect(t, s, api.DeviceToken, api.ActEdit, "x/A.LOG", true) != api.RuleRefuse || effect(t, s, api.DeviceToken, api.ActEdit, "x/a.log", false) != api.RuleAllow ||
		effect(t, s, api.AgentToken, api.ActEdit, "a.log", true) != api.RuleAllow {
		t.Error("a rule about appending by people")
	}
}

func TestSandboxesAndSteeringFiles(t *testing.T) {
	s := set(t)
	for _, p := range []string{
		"CLAUDE.md", "a/b/claude.MD", "AGENTS.md", "x/.claude/settings.json", ".claude/hooks/a.sh", ".cursor/rules/x.mdc", ".mcp.json", "p/.mcp.json",
		"CLAUDE.md. ", ".Claude./x", ".vscode/mcp.json", ".github/copilot-instructions.md", "AGENT\u017f.md",
	} {
		if !rules.Steers(p) {
			t.Errorf("%q steers agents", p)
		}
		for _, act := range []api.Act{api.ActCreate, api.ActEdit, api.ActDelete} {
			if got := effect(t, s, api.SandboxToken, act, p, true); got != api.RuleHold {
				t.Errorf("a sandbox: %s %q: %s", act, p, got)
			}
			if effect(t, s, api.AgentToken, act, p, true) != api.RuleAllow || effect(t, s, api.DeviceToken, act, p, true) != api.RuleAllow {
				t.Errorf("others: %s %q", act, p)
			}
		}
	}
	for _, p := range []string{"notes/claude.txt", "MYCLAUDE.md", "claude/a", "a.claude/b", "src/main.go", "CLAUDE.md.bak", "docs/CLAUDE.md/x"} {
		if rules.Steers(p) || effect(t, s, api.SandboxToken, api.ActCreate, p, false) != api.RuleAllow {
			t.Errorf("%q is a file like others", p)
		}
	}
	free := set(t, api.Rule{ID: "free", Who: []api.TokenKind{api.SandboxToken}, Where: []string{"CLAUDE.md"}})
	if effect(t, free, api.SandboxToken, api.ActEdit, "a/CLAUDE.md", false) != api.RuleAllow || effect(t, free, api.SandboxToken, api.ActEdit, "AGENTS.md", false) != api.RuleHold {
		t.Error("an earlier rule lifts the one that always applies, where it says so")
	}
	if !s.Concerns(api.SandboxToken) || s.Concerns(api.AgentToken) || s.Concerns(api.DeviceToken) || (*rules.Set)(nil).Concerns(api.SandboxToken) {
		t.Error("Concerns")
	}
}

func TestAppendsIsAskedOnlyWhenItMatters(t *testing.T) {
	broken := errors.New("broken")
	ask := func() (bool, error) { return false, broken }
	for _, r := range []api.Rule{{ID: "read-only"}, {ID: "never-delete"}, {ID: "append-only", Where: []string{"other/"}}} {
		if _, err := set(t, r).Decide(api.AgentToken, api.ActEdit, "a", ask); err != nil {
			t.Errorf("%s asked", r.ID)
		}
	}
	if _, err := set(t, api.Rule{ID: "append-only"}).Decide(api.AgentToken, api.ActEdit, "a", ask); err != broken {
		t.Errorf("got %v", err)
	}
	// Once is enough, also when several rules want to know.
	n := 0
	_, err := set(t, api.Rule{ID: "append-only"}, api.Rule{ID: rules.Own, What: []api.Act{api.ActEdit}, Effect: api.RuleHold}).
		Decide(api.AgentToken, api.ActEdit, "a", func() (bool, error) { n++; return true, nil })
	if err != nil || n != 1 {
		t.Errorf("asked %d times, %v", n, err)
	}
}

func TestVerdictTakesTheStrictest(t *testing.T) {
	hold, refuse, propose, allow := set(t, api.Rule{ID: "ask-first"}), set(t, api.Rule{ID: "read-only"}), set(t, api.Rule{ID: "propose"}), set(t, api.Rule{ID: "free"})
	var v rules.Verdict
	n := 0
	add := func(s *rules.Set, path string) {
		r, _ := s.Decide(api.AgentToken, api.ActCreate, path, nil)
		n++
		v.Add(r, api.ActCreate, path, strconv.Itoa(n))
	}
	add(allow, "a")
	if v.Effect() != api.RuleAllow || v.Files != 0 {
		t.Error(v)
	}
	add(propose, "b")
	add(hold, "c")
	add(propose, "d")
	add(hold, "e")
	if v.Effect() != api.RuleHold || !slices.Equal(v.Paths, []string{"c", "e"}) || v.Files != 2 {
		t.Errorf("%+v", v)
	}
	held := v.Held("hold_1")
	if api.CodeOf(held) != api.CodeHeld || held.Hold != "hold_1" || !strings.Contains(held.Message, "c and 1 more") || !strings.Contains(held.Message, "Agents ask before") {
		t.Error(held)
	}
	add(refuse, "f")
	add(hold, "g")
	if got := v.Refusal(); api.CodeOf(got) != api.CodeForbidden || !strings.Contains(got.Message, "Creating f is not allowed") || v.Files != 1 {
		t.Error(got)
	}
	for i := range 100 {
		add(refuse, string(rune('a'+i%26)))
	}
	if v.Files != 101 || len(v.Paths) != api.HoldPaths {
		t.Errorf("%d files, %d paths", v.Files, len(v.Paths))
	}
}

func TestVerdictCountsFilesOnce(t *testing.T) {
	r, _ := set(t, api.Rule{ID: "ask-first"}).Decide(api.AgentToken, api.ActCreate, "new", nil)
	var v rules.Verdict
	v.Add(r, api.ActDelete, "old", "")
	v.Add(r, api.ActCreate, "new", "")
	if v.Files != 0 || !slices.Equal(v.Paths, []string{"old", "new"}) {
		t.Errorf("only folders: %d files, %q", v.Files, v.Paths)
	}
	for _, name := range []string{"a", "b"} {
		v.Add(r, api.ActDelete, "old/"+name, name)
		v.Add(r, api.ActCreate, "new/"+name, name)
	}
	v.Add(r, api.ActCreate, "more", "")
	if v.Files != 2 || !slices.Equal(v.Paths, []string{"old/a", "old/b"}) {
		t.Errorf("two files moved with their folder: %d files, %q", v.Files, v.Paths)
	}
}

func TestWithinHidesOtherPlaces(t *testing.T) {
	list := []api.Rule{
		{ID: "read-only", Where: []string{"legal/secret/", "open/a/", "*.log"}}, {ID: "free"}, {ID: "propose", Where: []string{"legal/", "Legal/**/*.md"}},
		{ID: "ask-first", Where: []string{"o*/x", "**/z", "Open/"}}, {ID: "never-delete", Where: []string{"plan.md"}},
	}
	got := ""
	for _, r := range rules.Within(list, "open") {
		got += r.ID + strings.Join(r.Where, " ") + ";"
	}
	if got != "read-onlyopen/a/ *.log;free;ask-firsto*/x **/z Open/;never-deleteplan.md;" {
		t.Error(got)
	}
	if len(rules.Within(list, "")) != len(list) || len(list[0].Where) != 3 {
		t.Error("the whole drive sees all of them")
	}
	if got := rules.Within(list[:1], "open/a/deep"); len(got) != 1 || len(got[0].Where) != 2 {
		t.Errorf("%+v", got)
	}
}

func TestCheck(t *testing.T) {
	for _, bad := range []api.Rule{
		{ID: "nope", Effect: api.RuleHold}, {Effect: api.RuleHold}, {ID: rules.Own}, {ID: rules.Own, Effect: "maybe"},
		{ID: "read-only", Effect: api.RuleAllow}, {ID: "never-delete", What: []api.Act{api.ActEdit}},
		{ID: rules.Own, Effect: api.RuleHold, Who: []api.TokenKind{"cat"}}, {ID: "propose", Who: []api.TokenKind{api.DeviceToken}},
		{ID: rules.Own, Effect: api.RuleHold, What: []api.Act{"look"}},
		{ID: rules.Own, Effect: api.RuleHold, Where: []string{"a/../b"}}, {ID: rules.Own, Effect: api.RuleHold, Where: []string{"a//b"}},
		{ID: rules.Own, Effect: api.RuleHold, Where: []string{""}}, {ID: rules.Own, Effect: api.RuleHold, Where: []string{"[z-a].md"}},
		{ID: rules.Own, Effect: api.RuleHold, Name: strings.Repeat("x", 101)},
		{ID: rules.Own, Effect: api.RuleHold, Where: slices.Repeat([]string{"a"}, api.MaxRulePaths+1)},
	} {
		if _, err := rules.Compile([]api.Rule{bad}, false); api.CodeOf(err) != api.CodeInvalid && api.CodeOf(err) != api.CodeBadName {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	if _, err := rules.Compile(slices.Repeat([]api.Rule{{ID: "free"}}, api.MaxRules+1), false); api.CodeOf(err) != api.CodeInvalid {
		t.Error(err)
	}
	r := api.Rule{ID: "append-only", Name: "ignored", Where: []string{"/logs/", "*.log"}}
	if err := rules.Check(&r); err != nil || r.Name != "Agents only add" || r.Effect != api.RuleRefuse || !slices.Equal(r.Where, []string{"logs/", "*.log"}) {
		t.Errorf("%+v %v", r, err)
	}
	if got := rules.Title(r); got != "Agents only add in logs/, *.log" {
		t.Error(got)
	}
	if got := rules.Title(api.Rule{ID: rules.Own, What: []api.Act{api.ActEdit, api.ActDelete}, Effect: api.RuleHold}); got != "ask a person when agents and sandboxes edit, delete" {
		t.Error(got)
	}
	for _, r := range slices.Concat(rules.Ready, rules.Always(false), rules.Always(true)) {
		if r.Name == "" || r.ID == "" {
			t.Errorf("%+v has no name", r)
		}
	}
}

func TestEverySteeringFileAndItsNeighbors(t *testing.T) {
	for _, tt := range []struct{ is, not string }{
		// What the agents of bonito connect read.
		{"CLAUDE.md x/CLAUDE.local.md .claude/settings.json .claude/skills/a/SKILL.md .claude.json p/.mcp.json .claude-plugin/plugin.json", "CLAUDE.txt x/claude .claudeignore claude/settings.json"},
		{"claude_desktop_config.json", "desktop_config.json"},
		{"AGENTS.md AGENTS.override.md .codex/config.toml .agents/skills/a/run.sh .codex-plugin/plugin.json", "AGENTS.md.orig codex/config.toml agents/list.md"},
		{".cursor/rules/a.mdc .cursor/mcp.json .cursorrules .cursor-plugin/x", "cursor/rules.md cursorrules"},
		{".vscode/mcp.json .copilot/mcp-config.json .github/copilot-instructions.md .github/instructions/go.instructions.md .github/prompts/a.prompt.md .github/agents/a.md .github/chatmodes/a.md .github/skills/a/b.sh .github/hooks/a.json",
			"copilot-instructions.md docs/instructions/a.md .github/ISSUE_TEMPLATE/bug.md .github/README.md .github/prompts"},
		{"GEMINI.md .gemini/settings.json", "gemini.txt"},
		{"opencode.json opencode.jsonc .opencode/command/a.md", "opencode.md"},
		{".windsurfrules .windsurf/rules/a.md .devin/config.json mcp_config.json", "windsurf.md"},
		{".rules .zed/tasks.json AGENT.md", "x.rules rules zed/tasks.json agent.txt"},
		// Other agents.
		{".clinerules .clinerules/a.md .roorules .roomodes .roo/rules/a.md .kilocodemodes .kilocode/rules/a.md .continuerules .continue/config.yaml", "clinerules.md roo/a.md"},
		{".kiro/steering/a.md .junie/guidelines.md .amazonq/rules/a.md .augment/rules/a.md .augment-guidelines .trae/rules/a.md .goosehints .aider.conf.yml CONVENTIONS.md", "conventions/a.md kiro/steering.md"},
		// Editors.
		{".vscode/tasks.json a/b/.vscode/settings.json .vscode/launch.json x/team.code-workspace .idea/workspace.xml .devcontainer/devcontainer.json .devcontainer.json",
			"tasks.json settings.json .vscode/extensions.json .vscode/old/tasks.json vscode/tasks.json .vscode/tasks.json.bak x.code-workspace/a code-workspace"},
		{".vimrc .gvimrc .exrc .nvimrc .nvim.lua .dir-locals.el", "vimrc init.lua dir-locals.el"},
		// Shells.
		{".envrc sub/.envrc .profile .bashrc .bash_profile .bash_login .bash_logout .bash_aliases .zshrc .zshenv .zprofile .zlogin .zlogout .kshrc .cshrc .tcshrc .login .logout .config/fish/config.fish",
			"envrc .envrc.example profile bashrc.md login config.fish .config/app.toml .bashrc.d"},
		{"mise.toml .mise.local.toml", "mise.md"},
		// Git.
		{".gitconfig .githooks/pre-commit .git-hooks/a .husky/pre-push .pre-commit-config.yaml lefthook.yml .lefthook-local.yml", ".gitignore githooks/a husky/a pre-commit-config.yaml"},
	} {
		for p := range strings.FieldsSeq(tt.is) {
			for _, at := range []string{p, "a/b/" + p, strings.ToUpper(p)} {
				if !rules.Steers(at) {
					t.Errorf("%q steers", at)
				}
			}
		}
		for p := range strings.FieldsSeq(tt.not) {
			if rules.Steers(p) || rules.Steers("a/b/"+p) {
				t.Errorf("%q is a file like others", p)
			}
		}
	}
	for _, w := range rules.Always(false)[0].Where {
		folder, name := path.Split(w)
		if folder != "" && !strings.HasPrefix(folder, "**/.") {
			t.Errorf("%q names a folder that does not start with a dot", w)
		}
		example := strings.TrimPrefix(folder, "**/") + strings.ReplaceAll(name, "*", "x")
		if !rules.Steers("a/" + example) {
			t.Errorf("%q does not cover %q", w, example)
		}
	}
}

func TestTheRuleThatMakesAgentsAskToo(t *testing.T) {
	r := api.Rule{ID: "steering"}
	if err := rules.Check(&r); err != nil || rules.Title(r) != "Agents ask before changing what agents and programs follow" {
		t.Fatalf("%v: %s", err, rules.Title(r))
	}
	s := set(t, r)
	for p, want := range map[string]api.Effect{"a/.vscode/tasks.json": api.RuleHold, "CLAUDE.md": api.RuleHold, "notes.md": api.RuleAllow} {
		if got := effect(t, s, api.AgentToken, api.ActEdit, p, true); got != want {
			t.Errorf("an agent and %s: %s", p, got)
		}
		if got := effect(t, s, api.DeviceToken, api.ActEdit, p, true); got != api.RuleAllow {
			t.Errorf("a person and %s: %s", p, got)
		}
	}
	if err := rules.Check(&api.Rule{ID: "steering", Where: []string{"docs/"}}); api.CodeOf(err) != api.CodeInvalid {
		t.Errorf("with a place: %v", err)
	}
	if got := rules.Within([]api.Rule{r}, "docs"); len(got) != 1 {
		t.Errorf("a folder token does not see it: %v", got)
	}
}

func TestWhoIsAskedInASharedDrive(t *testing.T) {
	off, on := api.Rule{ID: "steering-off"}, api.Rule{ID: "steering"}
	for _, tt := range []struct {
		list           []api.Rule
		shared         bool
		agent, sandbox api.Effect
	}{
		{nil, false, api.RuleAllow, api.RuleHold},
		{nil, true, api.RuleHold, api.RuleHold},
		{[]api.Rule{on}, false, api.RuleHold, api.RuleHold},
		{[]api.Rule{off}, true, api.RuleAllow, api.RuleHold},
		{[]api.Rule{{ID: "free", Where: []string{"a/"}}}, true, api.RuleAllow, api.RuleAllow},
	} {
		s, err := rules.Compile(tt.list, tt.shared)
		if err != nil {
			t.Fatal(err)
		}
		for who, want := range map[api.TokenKind]api.Effect{api.AgentToken: tt.agent, api.SandboxToken: tt.sandbox, api.DeviceToken: api.RuleAllow} {
			if got := effect(t, s, who, api.ActEdit, "a/CLAUDE.md", true); got != want {
				t.Errorf("%+v shared %v, %s: %s", tt.list, tt.shared, who, got)
			}
			if got := effect(t, s, who, api.ActEdit, "a/notes.md", true); got != api.RuleAllow {
				t.Errorf("%+v shared %v, %s and another file: %s", tt.list, tt.shared, who, got)
			}
		}
	}
}

// The quick ways to match have to agree with the expression of the pattern.
func TestPlacesMatchAsTheirPatterns(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	some := func(from ...string) string { return from[random.IntN(len(from))] }
	for range 20000 {
		w, p := some("", "", "**/", "*"), some("a", "b", ".a", "x.a")
		for range random.IntN(3) {
			w += some("a", ".a", "b", "x.a", "*") + "/"
			p += "/" + some("a", ".a", "b", "x.a", "A")
		}
		w += some("a", ".a", "**", "*.a", "x.a")
		glob, err := names.Glob(w)
		if err != nil || strings.Contains(strings.ReplaceAll(w, "**/", ""), "***") {
			continue
		}
		got := effect(t, set(t, api.Rule{ID: "read-only", Where: []string{w}}), api.AgentToken, api.ActEdit, p, false) == api.RuleRefuse
		if want := glob.MatchString(strings.ToLower(p)); got != want {
			t.Fatalf("%q and %q: %v, want %v", w, p, got, want)
		}
	}
}
