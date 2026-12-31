package connect

import (
	_ "embed"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

//go:embed skill.txt
var skillTemplate string

// The marker carries a sum of the rest of the file, so an edited skill shows.
var marker = regexp.MustCompile(`<!-- installed by bonito connect ([0-9a-f]{64}) -->`)

// What a skill says about working without the tools. The command line gives an
// agent its own access only where it knows the agent's shell, and otherwise that
// of the person. Many agents read the skills of others, so both texts say it.
const (
	inItsShell = "If the MCP tools are missing, or in a mounted folder, use the `bonito` command\n" +
		"line if you are Claude Code, Codex, Cursor or Gemini CLI. In your shell it has the\n" +
		"access you were connected with: `bonito search`, `ls`, `cat --rev`, `grep`, `find`,\n" +
		"`put`, `edit`, `mv`, `rm`, `history`, `diff`, `trash`, `restore` and `undo`. The last\n" +
		"two ask first unless you add `--yes`. `bonito edit --json-edits -` changes several\n" +
		"files at once, so that nobody sees half of it. Paths start at the top of the\n" +
		"drive. Any other agent: do not run it, as it would act as your user. Ask them."
	notInItsShell = "If the MCP tools are missing, stop and ask your user to run `bonito connect`. Do\n" +
		"not run the `bonito` command yourself: here it acts as your user, without the\n" +
		"limits you were connected with."
)

// InShell reports whether the command line knows the shell of this client.
func (c Client) InShell() bool {
	return slices.Contains([]string{"claude", "codex", "cursor", "gemini"}, c.ID)
}

func (c Client) skillText(m Machine, name string) []byte {
	without := notInItsShell
	for _, other := range clients {
		if other.InShell() && other.skillPath(m, name) == c.skillPath(m, name) {
			without = inItsShell
		}
	}
	text := strings.NewReplacer("\r\n", "\n", "{{.Name}}", name, "{{.Without}}", without).Replace(skillTemplate)
	line := "<!-- installed by bonito connect " + sum([]byte(strings.Replace(text, "{{.Marker}}", "", 1))) + " -->"
	return []byte(strings.Replace(text, "{{.Marker}}", line, 1))
}

// unedited reports whether data is a skill we wrote and nobody changed.
func unedited(data []byte) bool {
	at := marker.FindSubmatchIndex(data)
	if at == nil {
		return false
	}
	rest := string(data[:at[0]]) + string(data[at[1]:])
	return sum([]byte(rest)) == string(data[at[2]:at[3]])
}

func (c Client) skillPath(m Machine, name string) string {
	return filepath.Join(c.skills(m), name, "SKILL.md")
}

func (c Client) addSkill(p *Plan, rec *receipt, m Machine, name string, store receipts) error {
	if c.skills == nil {
		return nil
	}
	path := c.skillPath(m, name)
	st, err := readState(path)
	if err != nil {
		return err
	}
	if st.existed && !unedited(st.data) {
		p.KeptSkillNote = fmt.Sprintf("%s was not written by Bonito or has been edited, so it was kept as it is.", path)
		p.Notes = append(p.Notes, p.KeptSkillNote)
		return nil
	}
	next := skillReceipt{Path: path}
	if rec.Skill != nil && rec.Skill.Path == path {
		next.Dirs = rec.Skill.Dirs
	}
	for _, other := range store.others {
		if other.Skill != nil {
			next.Dirs = union(next.Dirs, other.Skill.Dirs)
		}
	}
	text := c.skillText(m, name)
	if !st.existed {
		next.Dirs = union(next.Dirs, missingDirs(path))
		st.mode = 0o600
	}
	rec.Skill = &next
	if st.existed && string(st.data) == string(text) {
		return nil
	}
	p.Changes = append(p.Changes, Change{Path: path, Before: st.data, After: text, Existed: st.existed, Mode: st.mode})
	p.diff = append(p.diff, fmt.Sprintf("+++ %s\n+ (the %s skill, %d lines)\n", path, name, strings.Count(string(text), "\n")))
	return nil
}

func (c Client) removeSkill(p *Plan, m Machine, name string, store receipts) error {
	if c.skills == nil {
		return nil
	}
	path := c.skillPath(m, name)
	var dirs []string
	if s := store.mine.Skill; s != nil {
		path, dirs = s.Path, s.Dirs
	}
	for _, other := range store.others {
		if other.Skill != nil && other.Skill.Path == path {
			return nil // another agent reads the same file
		}
	}
	st, err := readState(path)
	if err != nil || !st.existed {
		return err
	}
	if st.link || !unedited(st.data) {
		p.Notes = append(p.Notes, fmt.Sprintf("%s is a link or has been edited, so it was kept. Delete it if you do not want it.", path))
		return nil
	}
	p.Changes = append(p.Changes, Change{Path: path, Before: st.data, Existed: true, Mode: st.mode, Delete: true})
	p.diff = append(p.diff, fmt.Sprintf("--- %s\n- (the %s skill)\n", path, name))
	p.prune = append(p.prune, dirs...)
	return nil
}
