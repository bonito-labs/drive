// Package connect adds the Bonito Drive MCP server and a short skill to the
// configuration of coding agents, and takes out exactly what it added.
package connect

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

// Machine is where files live.
type Machine struct {
	Home   string
	OS     string // as runtime.GOOS
	Getenv func(string) string
}

func (m Machine) env(name, otherwise string) string {
	if m.Getenv != nil {
		if v := m.Getenv(name); v != "" {
			return v
		}
	}
	return otherwise
}

func (m Machine) home(elem ...string) string {
	return filepath.Join(append([]string{m.Home}, elem...)...)
}

// Server is the MCP entry. Command is used if set, else URL.
type Server struct {
	Name    string // such as "bonito" or "bonito-research"
	Command string
	Args    []string
	Env     map[string]string
	URL     string
	Token   string
}

// TokenVar is the variable a client reads the token from when none is written.
const TokenVar = "BONITO_TOKEN"

func (s Server) check(m Machine) error {
	if m.Home == "" {
		return errors.New("the home folder is not known; set HOME and try again")
	}
	if err := checkName(s.Name); err != nil {
		return err
	}
	if strings.ContainsFunc(s.Token, func(r rune) bool {
		return r <= ' ' || r > '~' || strings.ContainsRune("\"'\\${}", r)
	}) {
		return errors.New("the token has characters that a token cannot have; copy it again")
	}
	if s.Command == "" {
		u, err := url.Parse(s.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return errors.New("the server needs a command, or an http or https address")
		}
		return nil
	}
	for k, v := range s.Env {
		if k == TokenVar || s.holdsToken(v) {
			return errors.New("a command entry must not carry the token; the bonito command reads its own")
		}
	}
	if s.holdsToken(s.Command) || slices.ContainsFunc(s.Args, s.holdsToken) {
		return errors.New("a command entry must not carry the token; the bonito command reads its own")
	}
	return nil
}

func (s Server) holdsToken(v string) bool {
	return strings.Contains(v, "bon_") || (s.Token != "" && strings.Contains(v, s.Token))
}

func checkName(name string) error {
	ok := name != "" && len(name) <= 64 && name != "servers" && name != "timeout" && name[0] != '-' &&
		!strings.ContainsFunc(name, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_')
		})
	if !ok {
		return errors.New("a server name uses lower case letters, digits, - and _, such as bonito-research")
	}
	return nil
}

// Installed reports whether the client's config folder exists.
func (c Client) Installed(m Machine) bool {
	fi, err := os.Stat(c.dir(m))
	return err == nil && fi.IsDir()
}

// state is one file as it was read.
type state struct {
	data    []byte
	existed bool
	mode    fs.FileMode
	link    bool
}

func readState(path string) (state, error) {
	st := state{mode: 0o600}
	if fi, err := os.Lstat(path); err == nil {
		st.link = fi.Mode()&fs.ModeSymlink != 0
	}
	real, err := resolve(path)
	if err != nil {
		return st, err
	}
	fi, err := os.Stat(real)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if !fi.Mode().IsRegular() {
		return st, fmt.Errorf("%s is not a plain file; move it away and try again", path)
	}
	st.data, err = os.ReadFile(real)
	st.existed, st.mode = true, fi.Mode().Perm()
	return st, err
}

// config is one client file, parsed.
type config struct {
	path string
	state
	doc document
}

func (c Client) open(path string) (config, error) {
	st, err := readState(path)
	if err != nil {
		return config{}, err
	}
	doc, err := c.parse(st.data)
	if err != nil {
		return config{}, fmt.Errorf("%s: %w; fix the file and try again", path, err)
	}
	return config{path, st, doc}, nil
}

func (c Client) parse(data []byte) (document, error) {
	if c.format == formatTOML {
		return parseTOMLDoc(data)
	}
	return parseJSONDoc(data, c.format == formatJSON, c.keys(data))
}

// Connect plans adding the server, and the skill when skill is true.
func (c Client) Connect(m Machine, s Server, skill bool) (*Plan, error) {
	if err := s.check(m); err != nil {
		return nil, err
	}
	want, notes, err := c.entry(s)
	if err != nil {
		return nil, err
	}
	store, err := loadReceipts(m, c.ID, s.Name)
	if err != nil {
		return nil, err
	}
	p := &Plan{Client: c, token: s.Token}
	rec := store.mine
	rec.Client, rec.Name = c.ID, s.Name

	cfg, err := c.pick(m, s.Name)
	if err != nil {
		return nil, err
	}
	if old := rec.Config; old != nil && old.Path != cfg.path {
		if other, err := c.open(old.Path); err == nil {
			if _, still := other.doc.entry(s.Name); still {
				return nil, fmt.Errorf("%s is connected in %s; disconnect that first, or connect this one under another name, such as %q", c.Name, old.Path, s.Name+"-2")
			}
		}
	}
	have, found := cfg.doc.entry(s.Name)
	if found && !ours(have, &s, store.found) && !(store.found && ours(have, recorded(rec.Target), true)) {
		return nil, foreign(cfg.path, s.Name)
	}
	if !found || !same(have, want, c.owned) {
		if err := c.plan(p, m, &rec, store.others, cfg, want); err != nil {
			return nil, err
		}
		if s.Token != "" && s.Command == "" && cfg.existed && cfg.mode&0o077 != 0 && m.OS != "windows" {
			p.Notes = append(p.Notes, fmt.Sprintf("Other users of this computer can read %s. Run: chmod 600 %q", cfg.path, cfg.path))
		}
	}
	if s.Command == "" {
		rec.Target = s.URL
	} else {
		rec.Target = s.Command
	}
	if skill {
		if err := c.addSkill(p, &rec, m, s.Name, store); err != nil {
			return nil, err
		}
	}
	if rec.Config != nil || rec.Skill != nil {
		change, err := store.save(rec)
		if err != nil {
			return nil, err
		}
		if change != nil && (len(p.Changes) > 0 || !store.found) {
			p.Changes = append([]Change{*change}, p.Changes...)
		}
	}
	p.Notes = append(p.Notes, notes...)
	p.Notes = append(p.Notes, c.notes...)
	return p, nil
}

// plan adds the config change to p and records how to take it back.
func (c Client) plan(p *Plan, m Machine, rec *receipt, others []receipt, cfg config, want []field) error {
	old := rec.Config
	if old != nil && old.Path != cfg.path {
		old = nil
	}
	_, inPlace := cfg.doc.entry(rec.Name)
	edits, parents, err := cfg.doc.set(rec.Name, want, c.owned)
	if err != nil {
		return fmt.Errorf("%s: %w", cfg.path, err)
	}
	after := applyEdits(cfg.data, edits)
	if err := c.verify(cfg.doc, after, rec.Name); err != nil {
		return fmt.Errorf("%s: %w", cfg.path, err)
	}
	if bytes.Equal(after, cfg.data) && cfg.existed {
		return nil
	}
	if had := cfg.doc.text(rec.Name); had != "" {
		p.show(cfg.path, had, after, c, rec.Name)
	} else {
		p.showEdits(cfg.path, cfg.data, edits)
	}
	p.Changes = append(p.Changes, Change{Path: cfg.path, Before: cfg.data, After: after, Existed: cfg.existed, Mode: cfg.mode})

	if inPlace && old == nil {
		return nil // Someone else wrote the entry, so there is nothing to record.
	}
	at, st, was, err := originFile(m, cfg.path)
	if err != nil {
		return err
	}
	// The first file is this one when nothing of ours is in it, and otherwise
	// what the origin says, as long as nobody else changed it since.
	var kept origin
	switch first, ok := was.undo(cfg.data); {
	case !inPlace && !sharing(others, cfg.path, cfg.doc):
		kept = newOrigin(cfg.data, after)
	case ok:
		kept = newOrigin(first, after)
	default:
		kept = origin{Blank: was.Blank}
	}
	if err := p.saveOrigin(at, st, &kept); err != nil {
		return err
	}
	next := &configReceipt{Path: cfg.path, Created: !cfg.existed, Parents: parents}
	if old != nil {
		next.Created = next.Created || old.Created
		next.Dirs = old.Dirs
		if inPlace {
			next.Parents = old.Parents
		}
	}
	next.Dirs = union(next.Dirs, missingDirs(cfg.path))
	// Entries under other names share the file and what we made in it, so
	// whichever is taken out last cleans up.
	for _, o := range others {
		if o.Config != nil && o.Config.Path == cfg.path {
			next.Created = next.Created || o.Config.Created
			next.Parents = max(next.Parents, o.Config.Parents)
			next.Dirs = union(next.Dirs, o.Config.Dirs)
		}
	}
	rec.Config = next
	return nil
}

// pick chooses the file that already holds the entry, else the first that
// exists, else where a new one goes.
func (c Client) pick(m Machine, name string) (config, error) {
	var first *config
	for _, path := range c.files(m) {
		cfg, err := c.open(path)
		if err != nil {
			return config{}, err
		}
		if _, ok := cfg.doc.entry(name); ok {
			return cfg, nil
		}
		if first == nil && cfg.existed {
			first = &cfg
		}
	}
	if first != nil {
		return *first, nil
	}
	return c.open(c.files(m)[0])
}

// verify checks that an edit left a file that parses and changed nothing but
// our entry.
func (c Client) verify(before document, after []byte, name string) error {
	doc, err := c.parse(after)
	if old, ok := before.(*jsonDoc); ok && err == nil {
		doc.(*jsonDoc).keys = old.keys
	}
	if err != nil || !reflect.DeepEqual(before.others(name), doc.others(name)) {
		return errors.New("cannot edit this file without changing other settings; add the server by hand")
	}
	return nil
}

// Disconnect plans taking out what Connect added under serverName.
func (c Client) Disconnect(m Machine, serverName string) (*Plan, error) {
	if m.Home == "" {
		return nil, errors.New("the home folder is not known; set HOME and try again")
	}
	if err := checkName(serverName); err != nil {
		return nil, err
	}
	store, err := loadReceipts(m, c.ID, serverName)
	if err != nil {
		return nil, err
	}
	p := &Plan{Client: c}
	rec := store.mine
	paths := c.files(m)
	if rec.Config != nil {
		paths = union(paths, []string{rec.Config.Path})
		// The other OpenCode file can hold a separate profile under the same
		// name. A recorded file that is gone may have been renamed to it.
		if _, err := os.Stat(rec.Config.Path); c.ID == "opencode" && err == nil {
			paths = []string{rec.Config.Path}
		}
	}
	found := false
	for _, path := range paths {
		cfg, err := c.open(path)
		if err != nil {
			return nil, err
		}
		have, ok := cfg.doc.entry(serverName)
		if !ok {
			// Taken out by hand: its origin must not stay behind.
			if rec.Config != nil && rec.Config.Path == path && !sharing(store.others, path, cfg.doc) {
				at, st, _, err := originFile(m, path)
				if err == nil {
					err = p.saveOrigin(at, st, nil)
				}
				if err != nil {
					return nil, err
				}
			}
			continue
		}
		if !ours(have, recorded(rec.Target), store.found) {
			return nil, foreign(path, serverName)
		}
		found = true
		if err := c.remove(p, m, rec.Config, store.others, cfg, serverName); err != nil {
			return nil, err
		}
	}
	if !found && !store.found {
		return p, nil
	}
	if err := c.removeSkill(p, m, serverName, store); err != nil {
		return nil, err
	}
	if store.found {
		p.Changes = append(p.Changes, Change{Path: store.path, Before: store.data, Existed: true, Mode: store.mode, Delete: true})
		p.prune = append(p.prune, rec.Home...)
	}
	if len(p.Changes) > 0 {
		p.Notes = append(p.Notes, c.notes...)
	}
	return p, nil
}

func (c Client) remove(p *Plan, m Machine, rec *configReceipt, others []receipt, cfg config, name string) error {
	if rec != nil && rec.Path != cfg.path {
		rec = nil
	}
	at, st, was, err := originFile(m, cfg.path)
	if err != nil {
		return err
	}
	first, exact := was.undo(cfg.data)
	// Without a record of this entry it may be in the first file, by hand.
	exact = exact && rec != nil
	more := sharing(others, cfg.path, cfg.doc)
	var after []byte
	if exact && !more {
		after = first
		p.show(cfg.path, cfg.doc.text(name), nil, c, name)
	} else {
		parents := -1
		if rec != nil {
			parents = rec.Parents
		}
		edits := cfg.doc.remove(name, parents)
		after = applyEdits(cfg.data, edits)
		if err := c.verify(cfg.doc, after, name); err != nil {
			return fmt.Errorf("%s: %w", cfg.path, err)
		}
		p.showEdits(cfg.path, cfg.data, edits)
		if !more && was.Blank != nil && blank(after) {
			after = []byte(*was.Blank)
		}
	}
	change := Change{Path: cfg.path, Before: cfg.data, After: after, Existed: true, Mode: cfg.mode}
	if rec != nil && rec.Created && !cfg.link && blank(after) {
		change.After, change.Delete = nil, true
		p.prune = append(p.prune, rec.Dirs...)
	}
	p.Changes = append(p.Changes, change)
	var next *origin
	switch {
	case !more:
	case exact:
		kept := newOrigin(first, after)
		next = &kept
	default:
		next = &origin{Blank: was.Blank}
	}
	return p.saveOrigin(at, st, next)
}

func blank(data []byte) bool {
	t := strings.TrimSpace(strings.TrimPrefix(string(data), "\ufeff"))
	return t == "" || strings.Join(strings.Fields(t), "") == "{}"
}

func foreign(path, name string) error {
	return fmt.Errorf("%s already has a server called %q that Bonito did not set up, so it was left alone; connect under another name, such as %q",
		path, name, name+"-drive")
}

// recorded stands for the server a receipt says we wrote.
func recorded(target string) *Server {
	if target == "" {
		return nil
	}
	return &Server{Command: target, URL: target}
}

// ours reports whether an entry is one Bonito wrote. s is what we are about to
// write, or the recorded target.
func ours(entry any, s *Server, recorded bool) bool {
	m, ok := entry.(map[string]any)
	if !ok {
		return false
	}
	var cmd []string
	switch v := m["command"].(type) {
	case string:
		cmd = []string{v}
	case []any:
		cmd = strs(v)
	}
	if args, ok := m["args"].([]any); ok {
		cmd = append(cmd, strs(args)...)
	}
	if len(cmd) > 0 {
		base := cmd[0][strings.LastIndexAny(cmd[0], `/\`)+1:]
		if (base == "bonito" || base == "bonito.exe") && slices.Contains(cmd[1:], "mcp") && (recorded || slices.Contains(cmd[1:], "--agent")) {
			return true
		}
		return s != nil && s.Command == cmd[0] && (recorded || slices.Equal(s.Args, cmd[1:]))
	}
	target, _ := m["url"].(string)
	if target == "" {
		target, _ = m["httpUrl"].(string)
	}
	if target == "" {
		return false
	}
	if s != nil && s.URL == target {
		return true
	}
	if m["bearer_token_env_var"] == TokenVar {
		return true
	}
	for _, key := range []string{"headers", "http_headers"} {
		headers, _ := m[key].(map[string]any)
		auth, _ := headers["Authorization"].(string)
		if strings.HasPrefix(auth, "Bearer bon_") || strings.HasPrefix(auth, "Bearer ") && strings.Contains(auth, TokenVar) {
			return true
		}
	}
	return false
}

func strs(list []any) []string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i], _ = v.(string)
	}
	return out
}
