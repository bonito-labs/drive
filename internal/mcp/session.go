package mcp

import (
	"crypto/rand"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

const (
	maxReads = 1000 // what a commit says it was made from
	maxKnown = 5000
)

// session is what the server remembers about one agent at work.
type session struct {
	name string

	mu       sync.Mutex
	known    map[string]view   // what the agent has seen, by entry id
	readAt   map[string]string // file ID last read or saved at each path
	reads    []api.Read        // newest last
	used     time.Time
	reviewed draftVersion // the last draft version this session saw

	keep  func(...api.Read) // both nil unless the session can outlive this process
	kept  func() []api.Read
	fresh []api.Read // cited but not kept yet
}

// view is how much of which revision the agent has seen.
type view struct {
	rev     int64
	whole   bool
	next    int         // the line to read next, when it reads a file part by part
	endings lineEndings // line endings seen in the contiguous prefix
	long    bool        // it was told that others changed more than an answer shows
}

type lineEndings uint8

const (
	endingLF lineEndings = 1 << iota
	endingCRLF
	mixedEndings = endingLF | endingCRLF
)

func newSession(name, client string) *session {
	if name == "" {
		name = sessionName(client, time.Now())
	}
	return &session{name: name, known: map[string]view{}, readAt: map[string]string{}}
}

// sessionName is short enough to type and says which agent it was, and when.
func sessionName(client string, now time.Time) string {
	client = strings.Trim(strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return '-'
	}, client[:min(len(client), 32)]), "-")
	if client == "" {
		client = "agent"
	}
	return client + "-" + now.Format("0102-1504") + "-" + strings.ToLower(rand.Text()[:4])
}

// A folder move can put a different file at the same path with the same rev.
func (s *session) rememberPath(path, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.readAt) >= maxKnown && s.readAt[path] == "" {
		clear(s.readAt)
	}
	s.readAt[path] = id
}

func (s *session) readID(path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.readAt[path]
}

// followPaths carries reads through this agent's moves, including files
// inside a moved folder. A delete (empty to) only retires the old names.
func (s *session) followPaths(from, to string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	moved := map[string]string{}
	for p, id := range s.readAt {
		if names.Within(p, from) {
			if to != "" {
				moved[to+p[len(from):]] = id
			}
			delete(s.readAt, p)
		} else if to != "" && names.Within(p, to) {
			delete(s.readAt, p)
		}
	}
	maps.Copy(s.readAt, moved)
}

// saw records that the agent has read a file revision, or part of it.
func (s *session) saw(id string, rev int64, whole bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cite(id, rev)
	old := s.known[id]
	if old.rev > rev {
		return // a look at an earlier version
	}
	if old.rev != rev {
		old = view{rev: rev}
	}
	old.whole = old.whole || whole
	s.set(id, old)
}

// sawLines combines consecutive pages. Numbered lines hide the difference
// between LF and CRLF, even when each page uses just one of them.
func (s *session) sawLines(id string, rev int64, first, next int, end bool, endings lineEndings) lineEndings {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cite(id, rev)
	v := s.known[id]
	if v.rev > rev {
		return endings
	}
	if v.rev != rev {
		v = view{rev: rev}
	}
	if first == 1 || first <= v.next {
		v.next = max(v.next, next)
		v.endings |= endings
		endings = v.endings
		v.whole = v.whole || end && endings != mixedEndings
	}
	s.set(id, v)
	return endings
}

func (s *session) set(id string, v view) {
	// Concurrent tool calls can finish out of revision order.
	old, ok := s.known[id]
	if old.rev > v.rev {
		return
	}
	if !ok && len(s.known) >= maxKnown {
		clear(s.known)
	}
	s.known[id] = v
}

// matched records a revision of which the agent saw a line or two. That is a
// source of its work but not enough to replace the file.
func (s *session) matched(id string, rev int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cite(id, rev)
}

func (s *session) cite(id string, rev int64) {
	r := api.Read{ID: id, Rev: rev}
	if i := slices.Index(s.reads, r); i >= 0 {
		s.reads = slices.Delete(s.reads, i, i+1)
	} else if len(s.reads) >= maxReads {
		s.reads = slices.Delete(s.reads, 0, 1)
	}
	if s.keep != nil && (len(s.fresh) == 0 || s.fresh[len(s.fresh)-1] != r) {
		s.fresh = append(s.fresh, r)
	}
	s.reads = append(s.reads, r)
}

// rev is the revision the agent last saw any of, or 0.
func (s *session) rev(id string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.known[id].rev
}

// whole is the revision the agent has seen all of, or 0.
func (s *session) whole(id string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v := s.known[id]; v.whole {
		return v.rev
	}
	return 0
}

// wrote records a revision that holds just what the agent wrote.
func (s *session) wrote(id string, rev int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.set(id, view{rev: rev, whole: true})
}

// follow records that the agent's own change took what it saw to a new revision.
func (s *session) follow(id string, rev int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.known[id]; ok {
		v.rev, v.next, v.endings = rev, 0, 0
		s.set(id, v)
	}
}

// revs are the revisions the agent has seen any of, newest first.
func (s *session) revs(id string) []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var all []int64
	for _, r := range s.reads {
		if r.ID == id {
			all = append(all, r.Rev)
		}
	}
	slices.Sort(all)
	slices.Reverse(all)
	return all
}

// seen is the newest view the agent has of a file, also from a search.
func (s *session) seen(id string) view {
	revs := s.revs(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.known[id]
	if v.rev == 0 && len(revs) > 0 {
		v.rev = revs[0]
	}
	return v
}

// moveTo records that the agent has been shown how the file went to rev.
func (s *session) moveTo(id string, rev int64, whole bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.set(id, view{rev: rev, whole: whole})
}

func (s *session) told(id string, rev int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.known[id]
	if v.rev != rev {
		v = view{rev: rev}
	}
	v.long = true
	s.set(id, v)
}

func (s *session) forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.known, id)
}

// keepFresh keeps what a call has read, before its answer goes out.
func (s *session) keepFresh() {
	s.mu.Lock()
	fresh := s.fresh
	s.fresh = nil
	s.mu.Unlock()
	if len(fresh) > 0 {
		s.keep(fresh...)
	}
}

func (s *session) sources() []api.Read {
	var kept []api.Read
	if s.kept != nil {
		kept = s.kept()
	}
	there := map[api.Read]bool{}
	for _, r := range kept {
		there[r] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// The kept ones are newest last, with those of this process among them,
	// unless they could not be kept.
	all := slices.DeleteFunc(slices.Clone(s.reads), func(r api.Read) bool { return there[r] })
	all = append(all, kept...)
	return all[max(0, len(all)-maxReads):]
}

// sawDraft remembers the version shown on the first page of review_draft.
func (s *session) sawDraft(v draftVersion) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reviewed = v
}

func (s *session) reviewedDraft(v draftVersion) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return v.id != "" && s.reviewed == v
}
