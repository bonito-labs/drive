package history

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// Origin says what a version of a file was made from.
type Origin struct {
	Entry  api.Entry  `json:"entry"` // the version
	Commit api.Commit `json:"commit"`
	Inputs []Input    `json:"inputs"` // what its writer had read, by path
	// Changed is true if any input is not as it was read.
	Changed bool `json:"changed"`
	// Incomplete identifies a restore whose writer cannot be determined.
	// Entry describes the restore. No commit or inputs have been inferred.
	Incomplete bool `json:"incomplete,omitempty"`
}

// Input is one file that was read, then and now.
type Input struct {
	ID    string     `json:"id"`
	Rev   int64      `json:"rev"` // as it was read
	Path  string     `json:"path"`
	Was   string     `json:"was,omitempty"` // the path it had when read, if it moved since
	State InputState `json:"state"`
	Now   *api.Entry `json:"now,omitempty"`
}

// InputState compares an input with what it is now.
type InputState string

const (
	Current InputState = "current" // holds the same
	Changed InputState = "changed"
	Gone    InputState = "gone" // deleted, or not visible any more
)

// Inputs says what a file was made from. Rev 0 means the last time its content
// changed.
func Inputs(ctx context.Context, d api.Drive, id string, rev int64) (Origin, error) {
	e, err := lastWritten(ctx, d, id, rev)
	if err != nil {
		return Origin{}, err
	}
	if e.incomplete {
		return Origin{Entry: e.Entry, Inputs: []Input{}, Incomplete: true}, nil
	}
	return origin(ctx, d, e.Entry, &memo{})
}

const writerPage = 20 // initial window for one writer or a small group

// A scoped page can be empty while there are older visible changes.
func checkCursor(page api.ChangePage, before int64) error {
	if page.More && (page.Next <= 0 || before != 0 && page.Next >= before) {
		return fmt.Errorf("The server did not go back in the history.")
	}
	return nil
}

type contentWriter struct {
	api.Entry
	incomplete bool
}

// lastWritten follows moves and mode changes back to the writer. If a
// restore has no unique visible writer, return the restore and incomplete=true.
func lastWritten(ctx context.Context, d api.Drive, id string, rev int64) (contentWriter, error) {
	before := int64(0)
	if rev != 0 {
		before = rev + 1
	}
	var held, found, restored *api.Entry
	var run *api.Change // oldest change so far in a run of matching bytes
	settled := func() bool {
		if run == nil {
			return false
		}
		c := run
		run = nil
		if restored == nil {
			// An undo can bring back the bytes of an earlier write.
			if found == nil || !c.Undo {
				found = &c.Entry
			}
			return !c.Undo
		}
		// A second independent run, or one with no visible writer,
		// makes the source uncertain. Never inspect candidate reads.
		if found != nil || c.Kind != api.OpPut || c.Undo {
			found = nil
			return true
		}
		found = &c.Entry
		return false
	}

	// A restore copies these fields as well as the content ID. A matching
	// version can itself follow a restore and a mode change. Track each
	// stamp we need and whether we have seen a match further back.
	type stamp struct {
		when time.Time
		exec bool
	}
	var targets map[stamp]bool
	var prev int64

	// A byte change usually settles this after two entries. Read a full
	// page only if a longer run or a restore needs one.
	limit := writerPage
pages:
	for {
		page, err := d.History(ctx, api.HistoryOptions{ID: id, Before: before, Limit: limit})
		if err != nil {
			return contentWriter{}, err
		}
		if err := checkCursor(page, before); err != nil {
			return contentWriter{}, err
		}
		for i := range page.Changes {
			c := &page.Changes[i]
			// A move into a shared folder looks like a restore. A gap in
			// per-file history can hide another writer of the same bytes.
			if restored != nil && prev > c.Seq {
				break pages
			}
			prev = c.PrevRev
			switch {
			case c.Entry.Kind != api.File:
				return contentWriter{}, api.Errorf(api.CodeInvalid, "%s is a folder. Ask about a file.", c.Entry.Path)
			case c.Entry.Deleted:
				continue
			case held == nil:
				held = &c.Entry
			}
			if c.Entry.CID != held.CID {
				if settled() {
					break pages
				}
				continue
			}
			key := stamp{c.Entry.ModTime.UTC(), c.Entry.Exec}
			if restored != nil {
				// Only the final state in a commit can be selected by revision.
				if _, ok := targets[key]; ok && (i == 0 || page.Changes[i-1].Seq != c.Seq) {
					targets[key] = true
				} else if run == nil {
					continue
				}
			}
			if c.Kind == api.OpRestore {
				if restored == nil {
					restored, found = &c.Entry, nil
					targets = make(map[stamp]bool)
				}
				targets[key] = false
				run = nil
				continue
			}
			run = c
		}
		if !page.More {
			settled()
			break
		}
		before, limit = page.Next, 0
	}
	if held == nil {
		return contentWriter{}, api.Errorf(api.CodeNotFound, "There is no such version.")
	}
	for _, matched := range targets {
		if !matched {
			found = nil
		}
	}
	if restored != nil && (found == nil || prev != 0) {
		e := *restored
		e.Actor, e.CopyOf = api.Actor{}, ""
		return contentWriter{Entry: e, incomplete: true}, nil
	}
	return contentWriter{Entry: *found}, nil
}

// memo remembers what many files have in common.
type memo struct {
	mu      sync.Mutex
	commits map[int64]api.Commit
	now     map[string]*api.Entry
	then    map[api.Read]api.Entry
}

func remember[K comparable, V any](m *memo, known *map[K]V, key K, find func() (V, error)) (V, error) {
	m.mu.Lock()
	v, ok := (*known)[key]
	m.mu.Unlock()
	if ok {
		return v, nil
	}
	v, err := find()
	if err != nil {
		return v, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if *known == nil {
		*known = map[K]V{}
	}
	(*known)[key] = v
	return v, nil
}

func origin(ctx context.Context, d api.Drive, e api.Entry, m *memo) (Origin, error) {
	o := Origin{Entry: e, Inputs: []Input{}}
	var err error
	o.Commit, err = remember(m, &m.commits, e.Rev, func() (api.Commit, error) { return d.CommitAt(ctx, e.Rev) })
	if err != nil {
		return o, err
	}
	newest := map[string]int64{}
	for _, r := range o.Commit.Reads {
		if r.ID != e.ID {
			newest[r.ID] = max(newest[r.ID], r.Rev)
		}
	}
	for id, rev := range newest {
		in := Input{ID: id, Rev: rev, State: Current}
		in.Now, err = remember(m, &m.now, id, func() (*api.Entry, error) {
			now, err := d.StatID(ctx, id)
			if isGone(err) {
				return nil, nil
			}
			return &now, err
		})
		if err != nil {
			return o, err
		}
		if in.Now == nil || in.Now.Rev != rev {
			then, err := remember(m, &m.then, api.Read{ID: id, Rev: rev}, func() (api.Entry, error) {
				was, err := d.Manifest(ctx, id, rev)
				if isGone(err) {
					err = nil
				}
				return was.Entry, err
			})
			if err != nil {
				return o, err
			}
			in.Path = then.Path
			switch {
			case in.Now == nil:
				in.State = Gone
			case in.Now.CID != then.CID && in.Now.Rev != e.Rev:
				in.State = Changed
			}
		}
		if in.Now != nil {
			if in.Path != in.Now.Path {
				in.Was = in.Path
			}
			in.Path = in.Now.Path
		}
		o.Changed = o.Changed || in.State != Current
		o.Inputs = append(o.Inputs, in)
	}
	slices.SortFunc(o.Inputs, func(a, b Input) int { return strings.Compare(a.Path+"\x00"+a.ID, b.Path+"\x00"+b.ID) })
	return o, nil
}
