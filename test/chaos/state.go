package chaos

import (
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// state is a drive rebuilt from its change feed, independent of any implementation.
type state struct {
	entries map[string]api.Entry
	kids    map[string]map[string]string // parent id, name, id
}

func newState() *state {
	return &state{entries: map[string]api.Entry{}, kids: map[string]map[string]string{}}
}

// set stores an entry and returns the id of another live entry that had its place.
func (s *state) set(e api.Entry) string {
	if old, ok := s.entries[e.ID]; ok && s.kids[old.Parent][old.Name] == e.ID {
		delete(s.kids[old.Parent], old.Name)
	}
	s.entries[e.ID] = e
	if e.Deleted {
		return ""
	}
	if s.kids[e.Parent] == nil {
		s.kids[e.Parent] = map[string]string{}
	}
	other := s.kids[e.Parent][e.Name]
	s.kids[e.Parent][e.Name] = e.ID
	return other
}

func (s *state) path(id string) (string, bool) {
	var parts []string
	for range 1000 {
		if id == api.RootID {
			slices.Reverse(parts)
			return strings.Join(parts, "/"), true
		}
		e, ok := s.entries[id]
		if !ok || e.Deleted {
			return "", false
		}
		parts = append(parts, e.Name)
		id = e.Parent
	}
	return "", false
}

// last is where an entry is, or was when it or a folder above it was deleted.
func (s *state) last(id string) string {
	e := s.entries[id]
	if e.Deleted || e.Parent == api.RootID {
		return e.Path
	}
	return s.last(e.Parent) + "/" + e.Name
}

func (s *state) find(p string) (api.Entry, bool) {
	id := api.RootID
	for part := range strings.SplitSeq(p, "/") {
		next, ok := s.kids[id][part]
		if !ok {
			return api.Entry{}, false
		}
		id = next
	}
	e := s.entries[id]
	e.Path = p
	return e, true
}

func (s *state) walk(id, at string, each func(e api.Entry)) {
	for name, kid := range s.kids[id] {
		e := s.entries[kid]
		e.Path = strings.TrimPrefix(at+"/"+name, "/")
		each(e)
		if e.Kind == api.Folder {
			s.walk(kid, e.Path, each)
		}
	}
}

func (s *state) live(prefix string) map[string]api.Entry {
	all := map[string]api.Entry{}
	s.walk(api.RootID, "", func(e api.Entry) {
		if names.Within(e.Path, prefix) {
			all[e.Path] = e
		}
	})
	return all
}

func same(a, b api.Entry) bool {
	return a.ID == b.ID && a.Parent == b.Parent && a.Name == b.Name && a.Path == b.Path && a.Kind == b.Kind &&
		a.Rev == b.Rev && a.Size == b.Size && a.CID == b.CID && a.Exec == b.Exec && a.Deleted == b.Deleted &&
		a.ModTime.Equal(b.ModTime) && a.Actor == b.Actor && a.CopyOf == b.CopyOf
}
