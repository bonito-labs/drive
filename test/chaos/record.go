// Package chaos lets random clients work on a drive while things break, writes
// down everything they tried and heard, and then checks that no acknowledged
// edit was lost and nothing happened that nobody asked for.
package chaos

import (
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/bonito-labs/drive/internal/api"
)

// Record is everything the clients did and saw. Ticks order events across clients.
type Record struct {
	tick atomic.Int64

	mu         sync.Mutex
	attempts   []*Attempt
	reviewed   map[string]bool // keys seen in a person's approval preview
	looks      []look
	pages      []page
	sightings  []sighting
	complaints []string
	trace      []string
}

// Attempt is one commit a client meant to make and the last thing it heard about it.
// Without Result or Refusal nobody knows whether it was applied.
type Attempt struct {
	Client     string
	Prefix     string
	Req        api.CommitRequest
	Bodies     [][]byte // content of each op, nil for ops without
	Adds       []string // lines that exist nowhere else
	Held       bool     // it had to wait for a person
	Start, End int64
	Result     *api.CommitResult
	Refusal    *api.Error
}

// look is one Stat by path. A nil entry means nothing was there.
type look struct {
	client, path string
	start, end   int64
	entry        *api.Entry
}

type page struct {
	client, prefix string
	start, after   int64
	got            api.ChangePage
}

// sighting is a moment at which the drive was known to have reached seq.
type sighting struct{ start, end, seq int64 }

func (r *Record) now() int64 { return r.tick.Add(1) }

func (r *Record) complain(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.complaints = append(r.complaints, fmt.Sprintf(format, args...))
}

func (r *Record) note(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trace = append(r.trace, fmt.Sprintf(format, args...))
}

func (r *Record) begin(a *Attempt) {
	a.Start = r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts = append(r.attempts, a)
}

// A client can lose every held reply before a person approves its request.
// The preview independently identifies those commits by their unique messages.
func (r *Record) review(shown api.HeldDetail) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reviewed == nil {
		r.reviewed = map[string]bool{}
	}
	for _, c := range shown.Commits {
		r.reviewed[c.Message] = true
		r.trace = append(r.trace, fmt.Sprintf("approval preview includes %s (%d files)", c.Message, shown.Hold.Files))
	}
}

func (r *Record) saw(start, seq int64) {
	end := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sightings = append(r.sightings, sighting{start, end, seq})
}

func (r *Record) looked(l look) {
	l.end = r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.looks = append(r.looks, l)
}

func (r *Record) paged(p page) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pages = append(r.pages, p)
}

// Trace is what happened, in order. The same plan on the same simulated target gives the same trace.
func (r *Record) Trace() []string { return r.trace }
