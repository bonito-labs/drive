package connect

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"unicode/utf8"
)

// A receipt records what one Connect added, so Disconnect can take exactly
// that out. It holds no tokens and nothing else from the client's files.
type receipt struct {
	Client string         `json:"client"`
	Name   string         `json:"name"`
	Target string         `json:"target,omitempty"` // the command or address
	Config *configReceipt `json:"config,omitempty"`
	Skill  *skillReceipt  `json:"skill,omitempty"`
	Home   []string       `json:"home_dirs,omitempty"` // folders made for the receipts
}

type configReceipt struct {
	Path    string   `json:"path"`
	Created bool     `json:"created,omitempty"` // we made the file
	Dirs    []string `json:"dirs,omitempty"`
	Parents int      `json:"parents"` // objects we made to hold the entry
}

type skillReceipt struct {
	Path string   `json:"path"`
	Dirs []string `json:"dirs,omitempty"`
}

// An origin says how a client file was before the first of our entries in it.
// Every entry shares it, so that they can be taken out in any order.
type origin struct {
	After string   `json:"after,omitempty"` // sum of the file as we left it
	Undo  []splice `json:"undo,omitempty"`  // from that file to the first one
	// Blank is the first file when there was nothing in it, which stays true
	// after others edit it.
	Blank *string `json:"blank,omitempty"`
}

func newOrigin(before, after []byte) origin {
	// The part that differs, cut between characters.
	start := 0
	for start < len(before) && start < len(after) && before[start] == after[start] {
		start++
	}
	for start > 0 && start < len(before) && !utf8.RuneStart(before[start]) {
		start--
	}
	end := 0
	for end < len(before)-start && end < len(after)-start && before[len(before)-1-end] == after[len(after)-1-end] {
		end++
	}
	for end > 0 && !utf8.RuneStart(before[len(before)-end]) {
		end--
	}
	o := origin{After: sum(after), Undo: []splice{{At: start, N: len(after) - start - end, Old: string(before[start : len(before)-end])}}}
	if blank(before) {
		o.Blank = new(string(before))
	}
	return o
}

// undo gives back the file from before, if data is just as we left it.
func (r origin) undo(data []byte) ([]byte, bool) {
	if len(r.Undo) == 0 || sum(data) != r.After {
		return nil, false
	}
	edits := make([]edit, len(r.Undo))
	last := 0
	for i, s := range r.Undo {
		if s.At < last || s.N < 0 || s.At+s.N > len(data) {
			return nil, false
		}
		last = s.At + s.N
		edits[i] = edit{s.At, last, s.Old}
	}
	return applyEdits(data, edits), true
}

type receipts struct {
	path   string
	found  bool
	mine   receipt
	others []receipt
	state
}

// bonitoHome is where Bonito keeps its own settings.
func bonitoHome(m Machine) string {
	var dir string
	switch m.OS {
	case "darwin":
		dir = m.home("Library", "Application Support", "bonito")
	case "windows":
		dir = filepath.Join(appData(m), "bonito")
	default:
		dir = filepath.Join(xdg(m), "bonito")
	}
	return m.env("BONITO_HOME", dir)
}

func loadReceipts(m Machine, client, name string) (receipts, error) {
	dir := filepath.Join(bonitoHome(m), "connect")
	r := receipts{path: filepath.Join(dir, client+"."+name+".json")}
	all, err := filepath.Glob(filepath.Join(globEscape(dir), "*.json"))
	if err != nil {
		return r, err
	}
	if r.state, err = readState(r.path); err != nil {
		return r, err
	}
	for _, path := range all {
		st, err := readState(path)
		if err != nil {
			return r, err
		}
		var one receipt
		if err := json.Unmarshal(st.data, &one); err != nil {
			if path != r.path {
				continue // it must not keep this one from being taken out
			}
			return r, fmt.Errorf("%s is damaged; delete it and try again", path)
		}
		if path == r.path {
			r.mine, r.found = one, true
		} else {
			r.others = append(r.others, one)
		}
	}
	return r, nil
}

// originFile is where the origin of the client file at path is kept.
func originFile(m Machine, path string) (string, state, origin, error) {
	at := filepath.Join(bonitoHome(m), "connect", sum([]byte(path))[:32]+".origin")
	st, err := readState(at)
	var o origin
	if err == nil && st.existed && json.Unmarshal(st.data, &o) != nil {
		o = origin{} // a damaged one is as good as none
	}
	return at, st, o, err
}

// saveOrigin adds the change that keeps next, or drops the file when next is nil.
func (p *Plan) saveOrigin(at string, st state, next *origin) error {
	if next == nil {
		if st.existed {
			p.Changes = append(p.Changes, Change{Path: at, Before: st.data, Existed: true, Mode: st.mode, Delete: true})
		}
		return nil
	}
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if data = append(data, '\n'); !st.existed || string(data) != string(st.data) {
		p.Changes = append(p.Changes, Change{Path: at, Before: st.data, After: data, Existed: st.existed, Mode: 0o600})
	}
	return nil
}

// sharing reports whether another entry that we added is in the file.
func sharing(others []receipt, path string, doc document) bool {
	return slices.ContainsFunc(others, func(o receipt) bool {
		if o.Config == nil || o.Config.Path != path {
			return false
		}
		_, ok := doc.entry(o.Name)
		return ok
	})
}

func globEscape(path string) string {
	out := make([]rune, 0, len(path))
	for _, c := range path {
		if c == '*' || c == '?' || c == '[' {
			out = append(out, '[', c, ']')
			continue
		}
		out = append(out, c)
	}
	return string(out)
}

// save returns the change that writes rec, or nil if it is as it was.
func (r receipts) save(rec receipt) (*Change, error) {
	for _, other := range r.others {
		rec.Home = union(rec.Home, other.Home)
	}
	if !r.found {
		rec.Home = union(rec.Home, missingDirs(r.path))
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	if r.found && string(data) == string(r.data) {
		return nil, nil
	}
	return &Change{Path: r.path, Before: r.data, After: data, Existed: r.existed, Mode: 0o600}, nil
}

// union adds what b has that a does not.
func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, v := range b {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}
