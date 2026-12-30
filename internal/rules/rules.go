// Package rules decides what may be changed in a drive, by whom and where. It
// knows nothing of how a drive is stored.
package rules

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// Own is the id of a rule that is not ready-made.
const Own = "own"

// Ready are the ready-made rules, without a place.
var Ready = []api.Rule{
	{ID: "propose", Name: "Agents propose changes", Effect: api.RulePropose},
	{ID: "ask-first", Name: "Agents ask before changing anything", Effect: api.RuleHold},
	{ID: "append-only", Name: "Agents only add", What: []api.Act{api.ActEdit, api.ActDelete}, Effect: api.RuleRefuse},
	{ID: "never-delete", Name: "Agents never delete", What: []api.Act{api.ActDelete}, Effect: api.RuleRefuse},
	{ID: "read-only", Name: "Agents only read", Effect: api.RuleRefuse},
	{ID: steeringID, Name: "Agents ask before changing what agents and programs follow", Effect: api.RuleHold},
	{ID: steeringOffID, Name: "Agents change what agents and programs follow without asking", Who: []api.TokenKind{api.AgentToken}, Effect: api.RuleAllow},
	{ID: "free", Name: "Agents and sandboxes may change everything", Effect: api.RuleAllow},
}

// The rules whose place is steering, so that it grows with the list.
const steeringID, steeringOffID = "steering", "steering-off"

// AboutSteering reports whether a rule decides about the files that agents and
// programs follow, and nothing else.
func AboutSteering(r api.Rule) bool { return r.ID == steeringID || r.ID == steeringOffID }

// steering are the files that coding agents, editors, shells and git take
// instructions or settings from, or run, because of where they are. A pattern
// that needs a folder names one that starts with a dot.
var steering = []string{
	// Agents.
	"CLAUDE.md", "CLAUDE.local.md", "AGENTS.md", "AGENTS.override.md", "AGENT.md", "GEMINI.md", "SKILL.md", "CONVENTIONS.md",
	"**/.claude/**", "**/.agents/**", "**/.codex/**", "**/.cursor/**", "**/.gemini/**", "**/.opencode/**", "**/.windsurf/**", "**/.devin/**",
	"**/.copilot/**", "**/.continue/**", "**/.roo/**", "**/.kilocode/**", "**/.kiro/**", "**/.junie/**", "**/.amazonq/**", "**/.clinerules/**",
	"**/.augment/**", "**/.trae/**", "**/.claude-plugin/**", "**/.codex-plugin/**", "**/.cursor-plugin/**",
	".claude.json", ".mcp.json", "mcp.json", "mcp_config.json", "opencode.json", "opencode.jsonc", "claude_desktop_config.json",
	".cursorrules", ".windsurfrules", ".clinerules", ".roorules", ".roomodes", ".kilocodemodes", ".continuerules", ".augment-guidelines",
	".goosehints", ".rules", ".aider.conf.yml",
	"**/.github/copilot-instructions.md", "**/.github/instructions/**", "**/.github/prompts/**", "**/.github/agents/**",
	"**/.github/chatmodes/**", "**/.github/skills/**", "**/.github/hooks/**",
	// Editors.
	"**/.vscode/tasks.json", "**/.vscode/settings.json", "**/.vscode/launch.json", "*.code-workspace", "**/.zed/**", "**/.idea/**",
	"**/.devcontainer/**", ".devcontainer.json", ".vimrc", ".gvimrc", ".exrc", ".nvimrc", ".nvim.lua", ".dir-locals.el",
	// Shells, and what they load on entering a folder.
	".envrc", ".profile", ".bashrc", ".bash_profile", ".bash_login", ".bash_logout", ".bash_aliases",
	".zshrc", ".zshenv", ".zprofile", ".zlogin", ".zlogout", ".kshrc", ".cshrc", ".tcshrc", ".login", ".logout", "**/.config/fish/**",
	"mise.toml", "mise.local.toml", ".mise.toml", ".mise.local.toml",
	// Git, and what installs its hooks.
	".gitconfig", "**/.githooks/**", "**/.git-hooks/**", "**/.husky/**", ".pre-commit-config.yaml",
	"lefthook.yml", "lefthook.yaml", ".lefthook.yml", ".lefthook.yaml", "lefthook-local.yml", ".lefthook-local.yml",
}

// Always are the rules that every drive has after its own. One that more people
// than one can open, or are invited to, is shared: there an agent would steer
// those of other people.
func Always(shared bool) []api.Rule {
	if shared {
		return []api.Rule{{
			ID: steeringID, Name: "Agents and sandboxes ask before changing what agents and programs follow", Who: []api.TokenKind{api.AgentToken, api.SandboxToken},
			Where: steering, Effect: api.RuleHold,
		}}
	}
	return []api.Rule{{
		ID: steeringID, Name: "Sandboxes ask before changing what agents and programs follow", Who: []api.TokenKind{api.SandboxToken},
		Where: steering, Effect: api.RuleHold,
	}}
}

var steers, steersShared = mustCompile(Always(false)), mustCompile(Always(true))

// Steers reports whether agents, editors, shells or git follow or run a file by
// itself.
func Steers(path string) bool { return steers.rules[0].covers(fold(path)) }

// Marked reports whether an agent or sandbox changed such a file, or its folder.
func Marked(c api.Change) bool {
	kind := c.Entry.Actor.Kind
	if kind != api.AgentToken && kind != api.SandboxToken {
		return false
	}
	below := ""
	if c.Entry.Kind == api.Folder {
		below = "/x"
	}
	return Steers(c.Entry.Path+below) || c.From != "" && Steers(c.From+below)
}

var strictness = map[api.Effect]int{api.RuleAllow: 1, api.RulePropose: 2, api.RuleHold: 3, api.RuleRefuse: 4}

// Set is a list of rules ready to use. The nil Set allows everything.
type Set struct{ rules []rule }

type rule struct {
	api.Rule
	everywhere bool
	// All of these are folded.
	folders []string
	names   []string // of files and folders at any depth
	inside  []string // names of folders at any depth, for what is in them
	parts   []string // the same for more than one name, between slashes
	ends    []string // how a path ends, after a slash in front of it
	globs   []*regexp.Regexp
}

// Compile checks rules and prepares them, with those that always apply after them.
func Compile(list []api.Rule, shared bool) (*Set, error) {
	if len(list) > api.MaxRules {
		return nil, api.Errorf(api.CodeInvalid, "A drive can have at most %d rules.", api.MaxRules)
	}
	set := &Set{}
	for _, r := range list {
		if err := Check(&r); err != nil {
			return nil, err
		}
		one, err := compile(r)
		if err != nil {
			return nil, err
		}
		set.rules = append(set.rules, one)
	}
	if shared {
		set.rules = append(set.rules, steersShared.rules...)
	} else {
		set.rules = append(set.rules, steers.rules...)
	}
	return set, nil
}

func mustCompile(list []api.Rule) *Set {
	set := &Set{}
	for _, r := range list {
		one, err := compile(r)
		if err != nil {
			panic(err)
		}
		set.rules = append(set.rules, one)
	}
	return set
}

func compile(r api.Rule) (rule, error) {
	where := r.Where
	if AboutSteering(r) {
		where = steering
	}
	one := rule{Rule: r, everywhere: len(where) == 0}
	for _, w := range where {
		if folder, ok := strings.CutSuffix(w, "/"); ok && !strings.ContainsAny(folder, "*?[") {
			one.folders = append(one.folders, fold(folder))
			continue
		}
		// These two are most of all patterns, and much quicker than an expression.
		inside, ok := strings.CutPrefix(w, "**/")
		if inside, ok = cutSuffix(inside, "/**", ok); ok && plain(inside) {
			one.inside = append(one.inside, names.Fold(inside))
			continue
		}
		if plain(w) {
			one.names = append(one.names, names.Fold(w))
			continue
		}
		if rest, ok := strings.CutPrefix(w, "**/"); ok {
			rest, below := strings.CutSuffix(rest, "/**")
			if plain(strings.ReplaceAll(rest, "/", "")) && below {
				one.parts = append(one.parts, "/"+names.Fold(rest)+"/")
				continue
			} else if plain(strings.ReplaceAll(rest, "/", "")) {
				one.ends = append(one.ends, "/"+names.Fold(rest))
				continue
			}
		}
		if end, ok := strings.CutPrefix(w, "*"); ok && plain(end) {
			one.ends = append(one.ends, names.Fold(end))
			continue
		}
		glob, err := names.Glob(names.Fold(w))
		if err != nil {
			return one, err
		}
		one.globs = append(one.globs, glob)
	}
	return one, nil
}

func plain(name string) bool { return name != "" && !strings.ContainsAny(name, `*?[]{}\/`) }

func cutSuffix(s, suffix string, also bool) (string, bool) {
	s, ok := strings.CutSuffix(s, suffix)
	return s, ok && also
}

// Check says what is wrong with a rule, and fills in what a ready-made one leaves out.
func Check(r *api.Rule) error {
	if i := slices.IndexFunc(Ready, func(t api.Rule) bool { return t.ID == r.ID }); i >= 0 {
		ready := Ready[i]
		if r.Effect != "" && r.Effect != ready.Effect || len(r.What) > 0 && !slices.Equal(r.What, ready.What) {
			return api.Errorf(api.CodeInvalid, "The rule %q cannot be changed. Give a rule of your own the id %q.", r.ID, Own)
		}
		if AboutSteering(*r) && len(r.Where) > 0 {
			return api.Errorf(api.CodeInvalid, "The rule %q knows its files, so give it no place.", r.ID)
		}
		r.Name, r.What, r.Effect = ready.Name, ready.What, ready.Effect
		if len(r.Who) == 0 {
			r.Who = ready.Who
		}
	} else if r.ID != Own {
		return api.Errorf(api.CodeInvalid, "%q is not a ready-made rule. Give a rule of your own the id %q.", r.ID, Own)
	}
	r.Name = names.Line(r.Name)
	if utf8.RuneCountInString(r.Name) > 100 {
		return api.Errorf(api.CodeInvalid, "The name of a rule can have at most 100 letters.")
	}
	if strictness[r.Effect] == 0 {
		return api.Errorf(api.CodeInvalid, "The effect of a rule is allow, propose, hold or refuse.")
	}
	for _, who := range r.Who {
		if who != api.DeviceToken && who != api.AgentToken && who != api.SandboxToken {
			return api.Errorf(api.CodeInvalid, "A rule is for device, agent or sandbox, not %q.", who)
		}
		if who == api.DeviceToken && r.Effect == api.RulePropose {
			return api.Errorf(api.CodeInvalid, "Only agents and sandboxes can be made to propose. A person can make a draft at any time.")
		}
	}
	for _, act := range r.What {
		if act != api.ActCreate && act != api.ActAppend && act != api.ActEdit && act != api.ActDelete {
			return api.Errorf(api.CodeInvalid, "A rule is about create, append, edit or delete, not %q.", act)
		}
	}
	if len(r.Where) > api.MaxRulePaths {
		return api.Errorf(api.CodeInvalid, "A rule can name at most %d places.", api.MaxRulePaths)
	}
	where := []string{}
	for _, w := range r.Where {
		folder := strings.HasSuffix(w, "/")
		p, err := names.Clean(strings.Trim(w, "/"))
		if err != nil {
			return err
		}
		if folder {
			p += "/"
		}
		where = append(where, p)
	}
	if r.Where = where; len(where) == 0 {
		r.Where = nil
	}
	return nil
}

// fold makes one of the names that some computer takes for the same: those that
// differ in case, and on Windows in spaces and dots at the end.
func fold(p string) string {
	p = names.Fold(p)
	if !strings.HasSuffix(p, ".") && !strings.HasSuffix(p, " ") &&
		!strings.Contains(p, "./") && !strings.Contains(p, " /") {
		return p
	}
	parts := strings.Split(p, "/")
	for i, part := range parts {
		if short := strings.TrimRight(part, " ."); short != "" {
			parts[i] = short
		}
	}
	return strings.Join(parts, "/")
}

func (r *rule) covers(folded string) bool {
	if r.everywhere {
		return true
	}
	if len(r.names) > 0 && slices.Contains(r.names, folded[strings.LastIndexByte(folded, '/')+1:]) {
		return true
	}
	for rest := folded; len(r.inside) > 0; {
		folder, below, more := strings.Cut(rest, "/")
		if !more {
			break
		}
		if slices.Contains(r.inside, folder) {
			return true
		}
		rest = below
	}
	if len(r.parts)+len(r.ends) > 0 {
		whole := "/" + folded
		if slices.ContainsFunc(r.parts, func(p string) bool { return strings.Contains(whole, p) }) ||
			slices.ContainsFunc(r.ends, func(e string) bool { return strings.HasSuffix(whole, e) }) {
			return true
		}
	}
	return slices.ContainsFunc(r.folders, func(f string) bool { return names.Within(folded, f) }) ||
		slices.ContainsFunc(r.globs, func(g *regexp.Regexp) bool { return g.MatchString(folded) })
}

func (r *rule) isFor(who api.TokenKind) bool {
	if len(r.Who) == 0 {
		return who != api.DeviceToken
	}
	return slices.Contains(r.Who, who)
}

// Concerns reports whether any rule but one that allows is for such a token.
func (s *Set) Concerns(who api.TokenKind) bool {
	return s != nil && slices.ContainsFunc(s.rules, func(r rule) bool { return r.Effect != api.RuleAllow && r.isFor(who) })
}

// Decide returns the rule that decides about one change, or nil if none does.
// appends is asked only when the answer depends on it.
func (s *Set) Decide(who api.TokenKind, act api.Act, path string, appends func() (bool, error)) (*api.Rule, error) {
	if s == nil {
		return nil, nil
	}
	folded := fold(path)
	asked := act != api.ActEdit
	for i := range s.rules {
		r := &s.rules[i]
		if !r.isFor(who) || !r.covers(folded) {
			continue
		}
		if len(r.What) > 0 {
			edits, adds := slices.Contains(r.What, api.ActEdit), slices.Contains(r.What, api.ActAppend)
			if !asked && edits != adds {
				yes, err := appends()
				if err != nil {
					return nil, err
				}
				if asked = true; yes {
					act = api.ActAppend
				}
			}
			if !slices.Contains(r.What, act) {
				continue
			}
		}
		return &r.Rule, nil
	}
	return nil, nil
}

// Verdict gathers what the rules say about the changes of one commit.
type Verdict struct {
	Rule  *api.Rule // the strictest, or nil when all is allowed
	Act   api.Act   // of the first change it decided
	Paths []string  // the first few files that it decided, or folders when there is no file
	Files int       // how many files it decided
	last  string    // the id of the newest of them
}

// Add takes in the decision about one change. A file that moves goes from one
// place and comes to another, and is still one file. For a folder, file is empty.
func (v *Verdict) Add(r *api.Rule, act api.Act, path, file string) {
	if r == nil || r.Effect == api.RuleAllow {
		return
	}
	if v.Rule == nil || strictness[r.Effect] > strictness[v.Rule.Effect] {
		*v = Verdict{Rule: r, Act: act}
	} else if strictness[r.Effect] < strictness[v.Rule.Effect] {
		return
	}
	if file != "" && file == v.last || file == "" && v.Files > 0 {
		return
	}
	if file != "" {
		if v.Files++; v.Files == 1 {
			v.Paths = nil
		}
		v.last = file
	}
	if len(v.Paths) < api.HoldPaths {
		v.Paths = append(v.Paths, path)
	}
}

// Effect is what happens to the commit.
func (v *Verdict) Effect() api.Effect {
	if v.Rule == nil {
		return api.RuleAllow
	}
	return v.Rule.Effect
}

var doing = map[api.Act]string{api.ActCreate: "Creating", api.ActAppend: "Adding to", api.ActEdit: "Changing", api.ActDelete: "Deleting"}

// Refusal is what the one who sent the commit is told.
func (v *Verdict) Refusal() *api.Error {
	return api.Errorf(api.CodeForbidden, "%s %s is not allowed by a rule of this drive: %s. Nothing was changed.", doing[v.Act], v.what(), Title(*v.Rule))
}

// Held is what they are told when a person has to decide.
func (v *Verdict) Held(id string) *api.Error { return Held(id, v.what(), *v.Rule) }

// Held says that a change to what waits for a person because of a rule.
func Held(id, what string, r api.Rule) *api.Error {
	e := api.Errorf(api.CodeHeld, "Changing %s needs a person's approval, so nothing was changed yet. The rule is: %s. To let it go ahead or refuse it: bonito approve %s, or bonito open to do it in a browser.", what, Title(r), id)
	e.Hold = id
	return e
}

func (v *Verdict) what() string { return Some(v.Paths, v.Files) }

// Some names the first of n paths and says how many more there are.
func Some(paths []string, n int) string {
	if n > 1 {
		return fmt.Sprintf("%s and %d more", paths[0], n-1)
	}
	return paths[0]
}

// Who says in words whom a rule is for.
func Who(r api.Rule) string {
	if len(r.Who) == 0 {
		return "agents and sandboxes"
	}
	var kinds []string
	for _, k := range r.Who {
		kinds = append(kinds, map[api.TokenKind]string{api.DeviceToken: "people", api.AgentToken: "agents", api.SandboxToken: "sandboxes"}[k])
	}
	return strings.Join(kinds, " and ")
}

// Title says a rule in a few words, with its place.
func Title(r api.Rule) string {
	title := r.Name
	if title == "" {
		what := "change"
		if len(r.What) > 0 {
			var acts []string
			for _, a := range r.What {
				acts = append(acts, map[api.Act]string{api.ActCreate: "create", api.ActAppend: "add to", api.ActEdit: "edit", api.ActDelete: "delete"}[a])
			}
			what = strings.Join(acts, ", ")
		}
		title = map[api.Effect]string{api.RuleAllow: "allow", api.RulePropose: "propose only", api.RuleHold: "ask a person", api.RuleRefuse: "refuse"}[r.Effect] +
			" when " + Who(r) + " " + what
	}
	if len(r.Where) == 0 || AboutSteering(r) {
		return title
	}
	return title + " in " + strings.Join(r.Where, ", ")
}

// Within returns the rules that reach into a folder, with only the places that
// do, so that who sees only that folder learns no names from outside.
func Within(list []api.Rule, folder string) []api.Rule {
	kept := []api.Rule{}
	for _, r := range list {
		if folder != "" && len(r.Where) > 0 {
			r.Where = slices.DeleteFunc(slices.Clone(r.Where), func(w string) bool {
				fixed := w
				if i := strings.IndexAny(w, "*?["); i >= 0 {
					fixed = w[:strings.LastIndex(w[:i], "/")+1]
				} else if !strings.Contains(w, "/") {
					return false // a name at any depth
				}
				fixed = fold(strings.TrimSuffix(fixed, "/"))
				return !names.Within(fixed, fold(folder)) && !names.Within(fold(folder), fixed)
			})
			if len(r.Where) == 0 {
				continue
			}
		}
		kept = append(kept, r)
	}
	return kept
}
