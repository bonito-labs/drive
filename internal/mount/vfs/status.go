package vfs

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// line is the state of the connection.
type line struct {
	mu      sync.Mutex
	state   State
	since   time.Time
	message string
	until   time.Time // no attempt before
	pause   time.Duration
}

// State is how the mount and its server get along.
type State string

const (
	Connected State = "connected"
	Offline   State = "offline"
	SignedOut State = "signed_out"
	Closed    State = "closed" // the server does not show the drive any more
)

func (l *line) wait() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return max(0, time.Until(l.until))
}

// trouble notes a failed call. Only what concerns the connection changes the state.
func (f *FS) trouble(err error) {
	if f.ctx.Err() != nil || !transient(err) {
		return
	}
	f.disconnected(err)
}

// disconnected notes that there is no connection because of err.
func (f *FS) disconnected(err error) {
	l := &f.line
	l.mu.Lock()
	defer l.mu.Unlock()
	state := Offline
	switch api.CodeOf(err) {
	case api.CodeUnauthorized:
		state = SignedOut
	case api.CodeNotFound:
		state = Closed
	}
	f.current.Store(false)
	now := time.Now()
	if l.state != state {
		l.state, l.since = state, now
		f.opt.Log("%s: %s", state, words(err))
	}
	l.message = words(err)
	if now.After(l.until) {
		l.pause = min(max(2*l.pause, 100*time.Millisecond), 10*time.Second)
		l.until = now.Add(l.pause)
	}
}

// fine notes that the server answered.
func (f *FS) fine() {
	l := &f.line
	l.mu.Lock()
	was := l.state
	if was != Connected {
		l.state, l.since = Connected, time.Now()
	}
	l.message, l.pause, l.until = "", 0, time.Time{}
	l.mu.Unlock()
	if was != Connected {
		if was != "" {
			f.opt.Log("connected")
		}
		nudge(f.wake)
		nudge(f.prod)
	}
}

// Problem is a change that the server does not take.
type Problem struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Status says how things are.
type Status struct {
	Drive       string    `json:"drive"`
	State       State     `json:"state"`
	Since       time.Time `json:"since"`
	Error       string    `json:"error,omitempty"`
	ReadOnly    bool      `json:"read_only,omitempty"`
	Unsent      int       `json:"unsent"`
	UnsentBytes int64     `json:"unsent_bytes"`
	UnsentPaths []string  `json:"unsent_paths,omitempty"` // the first few
	Refused     int       `json:"refused,omitempty"`      // how many of the unsent have a problem
	Problems    []Problem `json:"problems,omitempty"`     // the first few
	Conflicts   []string  `json:"conflicts,omitempty"`    // conflict copies that are still there
	Hidden      []string  `json:"hidden,omitempty"`       // files on the drive that are not shown here, see repository
	Held        []Held    `json:"held,omitempty"`
	Local       int       `json:"local,omitempty"`       // names that are only on this computer
	LocalPaths  []string  `json:"local_paths,omitempty"` // the first few
	Full        bool      `json:"full,omitempty"`        // the disk of this computer has no room for more
	Files       int       `json:"files"`
	Seq         int64     `json:"seq"`
	Cached      int64     `json:"cached"`

	Reused []ReusedName `json:"reused,omitempty"` // files made here at names other files moved from

	Blocked      int      `json:"blocked,omitempty"` // unsent changes waiting on a folder, apart from Refused
	BlockedPaths []string `json:"blocked_paths,omitempty"`
}

const statusPaths = 20

// label names an unsent change: where the file is, or was before it was deleted.
func (f *FS) label(n *node) string {
	if n.shown() {
		return f.path(n)
	}
	return strings.TrimPrefix(f.serverFolder(n)+"/"+n.RName, "/")
}

// Status describes the mount for a person.
func (f *FS) Status() Status {
	f.line.mu.Lock()
	s := Status{State: f.line.state, Since: f.line.since, Error: f.line.message}
	f.line.mu.Unlock()
	if s.State == "" {
		s.State = Offline
	}
	s.Cached, s.Full = f.cache.Used(), f.full()
	stay := f.staying()
	s.Local, s.LocalPaths = len(stay), stay[:min(len(stay), statusPaths)]
	f.mu.Lock()
	defer f.mu.Unlock()
	s.Drive, s.ReadOnly, s.Seq, s.Files = f.info.Name, !f.info.Write, f.seq, len(f.byID)-1
	s.Held = append(s.Held, f.held...)
	s.Hidden = f.headsHidden()
	for _, n := range f.dirty {
		if f.heldBy(n) != "" {
			continue
		}
		s.Unsent++
		if n.Dirty && !n.Gone {
			s.UnsentBytes += n.size()
		}
		p := f.label(n)
		s.UnsentPaths = first(s.UnsentPaths, p, strings.Compare)
		if n.problem != "" {
			s.Refused++
			message := n.problem
			if n.Hold != "" && !localDecision(n.Hold) && s.State != Connected {
				message = lastApproval + " Reconnect to check the decision."
			}
			s.Problems = first(s.Problems, Problem{p, message}, func(a, b Problem) int { return strings.Compare(a.Path, b.Path) })
		} else if f.blockingFolder(n) != nil {
			s.Blocked++
			s.BlockedPaths = first(s.BlockedPaths, p, strings.Compare)
		}
	}
	for _, g := range f.pendingDeletes() {
		s.Unsent++
		s.UnsentPaths = first(s.UnsentPaths, g.Path, strings.Compare)
	}
	for _, h := range f.withdrawals {
		s.Unsent++
		s.UnsentPaths = first(s.UnsentPaths, h.Path, strings.Compare)
		if h.wait {
			s.Refused++
			s.Problems = first(s.Problems, Problem{h.Path, "An earlier save could not be withdrawn. It still needs approval."}, func(a, b Problem) int { return strings.Compare(a.Path, b.Path) })
		}
	}
	for _, n := range f.byID {
		if n.CopyOf != "" && n.shown() {
			s.Conflicts = first(s.Conflicts, f.path(n), strings.Compare)
		}
		if n.Reuse != nil {
			if pair, ok := f.reusedName(n); ok {
				s.Reused = first(s.Reused, pair, func(a, b ReusedName) int { return strings.Compare(a.Path, b.Path) })
			}
		}
	}
	return s
}

// first adds v to a sorted list that keeps only the first few.
func first[T any](list []T, v T, compare func(T, T) int) []T {
	i, _ := slices.BinarySearchFunc(list, v, compare)
	if i == statusPaths {
		return list
	}
	list = slices.Insert(list, i, v)
	return list[:min(len(list), statusPaths)]
}

// staying lists what has a name that never leaves this computer, without what
// the system puts in folders by itself.
func (f *FS) staying() []string {
	var out []string
	f.mu.Lock()
	for _, n := range f.nodes {
		if n.Private && f.reachable(n) {
			out = append(out, f.path(n))
		}
	}
	f.mu.Unlock()
	folders := f.eachLocal(fsys.Root)
	for _, e := range folders {
		ino, err := strconv.ParseUint(e.Name, 10, 64)
		if err != nil {
			continue
		}
		f.mu.Lock()
		n := f.nodes[fsys.Ino(ino)]
		if n == nil || n != f.root && !f.reachable(n) {
			f.mu.Unlock()
			continue
		}
		dir := f.path(n)
		f.mu.Unlock()
		for _, c := range f.eachLocal(e.Attr.Ino) {
			if !clutter(c.Name) {
				out = append(out, strings.TrimPrefix(dir+"/"+c.Name, "/"))
			}
		}
	}
	slices.Sort(out)
	return out
}

func (f *FS) eachLocal(dir fsys.Ino) []fsys.DirEntry {
	var out []fsys.DirEntry
	for after := uint64(0); ; {
		page, end, err := f.local.Readdir(f.ctx, dir, after, 1000)
		out = append(out, page...)
		if err != nil || end || len(page) == 0 {
			return out
		}
		after = page[len(page)-1].Cookie
	}
}

// heldBy is the held delete that n is part of.
func (f *FS) heldBy(n *node) string {
	for ; n != nil && n.Gone; n = f.byID[n.RParent] {
		if n.Hold != "" {
			return n.Hold
		}
	}
	return ""
}

// unsent lists what is left to send, without the deletes that a person decides on.
func (f *FS) unsent() []*node {
	var out []*node
	for _, n := range f.dirty {
		if n.Back || f.heldBy(n) == "" {
			out = append(out, n)
		}
	}
	return out
}

// Flush waits until nothing is left to send. It returns how many changes are
// still unsent when ctx ends.
func (f *FS) Flush(ctx context.Context) int {
	f.mu.Lock()
	past := time.Now().Add(-time.Hour)
	for _, n := range f.unsent() {
		// Nobody will write any more: no need to wait and see.
		n.wrote, n.moved, n.since, n.signal, n.gap = past, past, past, past, 0
		if n.failures == 0 && n.problem == "" {
			n.retry = time.Time{}
		}
	}
	f.deleted, f.deleting = past, past
	f.mu.Unlock()
	nudge(f.wake)
	for {
		f.mu.Lock()
		unsent, changed := f.unsent(), f.changed
		left, stuck := len(unsent)+len(f.pendingDeletes())+len(f.withdrawals), 0
		for _, h := range f.withdrawals {
			if h.wait {
				stuck++
			}
		}
		for _, n := range unsent {
			if n.problem != "" {
				stuck++
			}
		}
		f.mu.Unlock()
		if left == 0 || stuck == left {
			return left
		}
		f.line.mu.Lock()
		closed := f.line.state == Closed || f.line.state == SignedOut
		f.line.mu.Unlock()
		if closed {
			return left
		}
		select {
		case <-ctx.Done():
			return left
		case <-changed:
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Seq is the last change applied, for tests and for waiting on a change.
func (f *FS) Seq() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return max(f.seq, f.acked)
}

const orphanTime = 2 * time.Minute

// keepHouse does what needs doing now and then.
func (f *FS) keepHouse() {
	defer f.wg.Done()
	quick, slow := time.NewTicker(100*time.Millisecond), time.NewTicker(5*time.Second)
	defer quick.Stop()
	defer slow.Stop()
	for {
		select {
		case <-f.ctx.Done():
			return
		case now := <-quick.C:
			f.mu.Lock()
			for _, n := range f.late {
				f.showLate(n, now)
			}
			if slices.ContainsFunc(f.held, func(h Held) bool { return h.back }) {
				f.showHeld(now)
			}
			for _, n := range f.hollow {
				if !n.Quiet || !f.empty(f.ctx, n) {
					delete(f.hollow, n.Ino)
				} else if now.UnixNano()-n.MTime > int64(time.Second) {
					f.gone(f.ctx, n, now)
				}
			}
			f.unlock()
		case now := <-slow.C:
			f.clean(now)
		}
	}
}

func (f *FS) clean(now time.Time) {
	f.files.idle(30 * time.Second)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, n := range f.orphans {
		if n.opens == 0 && now.Sub(n.last) > orphanTime {
			f.forget(n)
		}
	}
	for k, v := range f.vacated {
		if now.Sub(v.at) > time.Minute && (!v.held || f.byID[v.id] == nil) {
			delete(f.vacated, k)
		}
	}
	for k, v := range f.left {
		if now.Sub(v.at) > raceWindow {
			delete(f.left, k)
		}
	}
	// Local bytes of files that are on the server count as cache.
	if f.opt.Cache <= 0 {
		return
	}
	used := f.cache.Used()
	type kept struct {
		n    *node
		size int64
	}
	var all []kept
	for _, n := range f.nodes {
		if n.Reuse != nil {
			f.confirmReuse(n, now)
		}
		if n.data != nil && !n.Dirty && n.shown() && !n.Private {
			size := n.data.local()
			used += size
			all = append(all, kept{n, size})
		}
	}
	limit := f.makeRoom(used)
	if used <= limit {
		return
	}
	slices.SortFunc(all, func(a, b kept) int { return a.n.data.used.Compare(b.n.data.used) })
	for _, k := range all {
		if used <= limit*9/10 {
			return
		}
		f.dropData(k.n)
		f.save(k.n)
		used -= k.size
	}
}

// Lock keeps the private folder of a mount that is not running from being
// mounted until it is closed. It fails with ErrBusy when the mount runs.
func Lock(dir string) (io.Closer, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lock, err := lockFile(filepath.Join(dir, "lock"))
	if err != nil {
		return nil, ErrBusy
	}
	return lock, nil
}

// Waiting lists the unsent changes in the private folder of a mount that is not
// running. It fails with ErrBusy when it runs.
func Waiting(dir string) ([]string, error) {
	s, err := InspectWaiting(dir)
	return s.Unsent, err
}

// Cut lists the paths among them that Mount does not send either, because not
// all of the file is on this computer.
func Cut(dir string) ([]string, error) {
	s, err := InspectWaiting(dir)
	return s.Cut, err
}

// Left lists what Waiting and Cut do, also after Close and on a full disk.
func (f *FS) Left() (all, cut []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.waiting(false)
	return s.Unsent, s.Cut
}
