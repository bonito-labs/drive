package history

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/merge"
	"github.com/bonito-labs/drive/internal/names"
)

// state is an entry at one moment, without its path.
type state struct {
	exists       bool // not deleted itself; a folder above it may be
	parent, name string
	exec         bool
	content      content
}

func stateOf(e api.Entry) state {
	return state{!e.Deleted, e.Parent, e.Name, e.Exec, content{cid: e.CID, size: e.Size, rev: e.Rev, exec: e.Exec}}
}

func (s state) same(o state) bool {
	return s.exists == o.exists && (!s.exists ||
		s.parent == o.parent && s.name == o.name && s.exec == o.exec && s.content.cid == o.content.cid)
}

// target is an entry that should change from now to want.
type target struct {
	id        string
	kind      api.Kind
	path      string // where it is or was last
	rev       int64
	now, want state
	merged    bool
	shared    bool         // another save requested this creation
	later     string       // who else changed it after the first selected change
	first     int64        // the first selected commit
	others    int64        // the last commit that is not selected and changed it
	back      int64        // the commit that brought it back after the same undo
	born      int64        // the selected commit that made it, or brought it back
	cameBack  bool         // that commit did not make it
	missing   bool         // it cannot be found, though nothing visible deleted it
	reason    string       // why it stays as it is
	paths     []string     // everywhere it has been
	kept      []merge.Span // lines of want where the change stays
	keptBy    string       // who changed those later
}

func (t *target) leave(reason string) *target {
	t.reason = reason
	return t
}

func (t *target) touched(folder string) bool {
	return slices.ContainsFunc(t.paths, func(p string) bool { return p != "" && names.Within(p, folder) })
}

// goal is how some entries should be, seen from seq.
type goal struct {
	review   *planReview
	seq      int64
	undoes   []int64
	scope    string
	targets  []*target
	copies   []copied
	rootID   string           // the entry requested by an in-place snapshot restore
	reserved map[string]bool  // current occupants of blocked snapshot destinations must stay
	prefix   string           // the one folder that the caller sees; what leaves it looks deleted
	dry      bool             // nothing may be uploaded
	expect   *api.Op          // has to hold for the commit
	stays    map[string]bool  // entries that were given up on before
	restored map[string]int64 // folders brought back after an earlier undo
}

// copied is a file or an empty folder to make at another path.
type copied struct {
	path string
	from api.Manifest
}

func (c copied) id() string { return "copy of " + c.from.Entry.ID + " at " + c.path }

const attempts = 8

var batchOps = api.MaxOps

// carryOut works out a goal and commits it, again if the drive changes meanwhile.
func carryOut(ctx context.Context, d api.Drive, o Options, find func(context.Context) (goal, error)) (result Result, err error) {
	result = Result{Seqs: []int64{}, Commits: []int64{}, Done: []Step{}, Left: []Step{}}
	refused := map[string]string{} // reasons by entry id
	done := map[string]Step{}
	defer func() { // also after an error, for the commits that were made
		result.Done = slices.AppendSeq(result.Done, maps.Values(done))
		slices.SortFunc(result.Done, byPath)
		slices.SortFunc(result.Left, byPath)
	}()
	for busy := 0; ; {
		g, err := find(ctx)
		if err != nil {
			return result, err
		}
		g.dry = o.DryRun || g.review != nil
		if len(result.Commits) == 0 {
			result.Scope = g.scope
			result.Seqs = append(result.Seqs[:0], g.undoes...)
		}
		for _, t := range g.targets {
			if reason := refused[t.id]; reason != "" && t.reason == "" {
				t.leave(reason)
			}
		}
		var clash []Step
		g.copies = slices.DeleteFunc(g.copies, func(c copied) bool {
			if reason := refused[c.id()]; reason != "" {
				clash = append(clash, Step{ID: c.from.Entry.ID, Path: c.path, Action: Left, Text: reason})
				return true
			}
			_, made := done[c.id()]
			return made
		})
		p, err := plan(ctx, d, g)
		if err != nil {
			return result, err
		}
		if p.back > 0 {
			// Within one run it is never a new request.
			again := o.Once || len(result.Commits) > 0 && p.back > result.Commits[0]
			switch {
			case o.DryRun:
				result.Scope = strings.TrimSpace(fmt.Sprintf("%s Commit %d brought back work removed by an earlier undo. This would undo it again.", g.scope, p.back))
			case g.review == nil && again:
				return result, api.Errorf(api.CodeStale, "Commit %d brought back work removed by an earlier undo. Preview the original selection again. Confirm only if you want to undo the restored work too.", p.back)
			}
		}
		if g.review != nil {
			result.Review, err = g.review.check(g, p, o, len(result.Commits) > 0 || len(refused) > 0)
			if err != nil {
				return result, err
			}
		}
		result.Left = append(p.left, clash...)
		// A large change takes several commits. The rest is planned again after each.
		some := min(len(p.ops), batchOps)
		var made map[string]bool
		if !o.DryRun && some > 0 {
			shared, checkErr := p.sharedUndo(g.review, some)
			if checkErr != nil {
				return result, checkErr
			}
			if g.review != nil {
				if err := g.uploadMerges(ctx, d, p.ops[:some]); err != nil {
					return result, err
				}
			}
			var committed api.CommitResult
			committed, err = d.Commit(ctx, api.CommitRequest{
				Key: api.NewKey(), Message: o.Message, Session: o.Session, Undoes: g.undoes, SharedUndo: shared, Deletes: o.Deletes, Ops: p.ops[:some],
			})
			if err == nil {
				busy = 0
				// Someone may have done the same a moment ago.
				made = map[string]bool{}
				for i, one := range committed.Results {
					if one.Outcome != api.Unchanged {
						owner := p.owners[i]
						made[owner] = true
						if g.review != nil {
							step := g.review.steps[owner]
							step.rev, step.partial = committed.Seq, true
							g.review.steps[owner] = step
						}
					}
				}
				if len(made) > 0 {
					result.Commits = append(result.Commits, committed.Seq)
				}
				// A move and an edit of one entry can span two commits.
				for _, owner := range p.owners[some:] {
					delete(made, owner)
				}
			}
		}
		var refusal *api.Error
		switch {
		case err == nil:
			for key, step := range p.done {
				if o.DryRun || made[cmp.Or(p.deletedWith[key], key)] {
					done[key] = step
					if g.review != nil {
						delete(g.review.steps, key)
					}
				}
			}
			if o.DryRun || some == len(p.ops) {
				return result, nil
			}
		case api.CodeOf(err) == api.CodeStale:
			if busy++; busy == attempts {
				if len(g.undoes) > 0 && len(result.Commits) > 0 {
					return result, api.Errorf(api.CodeStale, "The drive kept changing, so the rest was not undone.")
				}
				return result, api.Errorf(api.CodeUnavailable, "The drive keeps changing while this runs. Try again in a moment.")
			}
		case errors.As(err, &refusal) && slices.Contains([]api.Code{api.CodeExists, api.CodeNotFound, api.CodeForbidden}, refusal.Code):
			id := ""
			if refusal.Op < some {
				id = p.owners[refusal.Op]
			}
			if id == "" || refused[id] != "" {
				return result, err
			}
			refused[id] = refusal.Message
		default:
			return result, err
		}
	}
}

func byPath(a, b Step) int { return strings.Compare(a.Path+"\x00"+a.ID, b.Path+"\x00"+b.ID) }

// planned is a list of ops that reach a goal in order.
type planned struct {
	back        int64 // a commit that took back an undo we would repeat
	ops         []api.Op
	owners      []string          // the entry each op is for
	done        map[string]Step   // by entry or copy
	deletedWith map[string]string // entry id to the folder whose delete takes it along
	left        []Step
	along       map[string]int64 // revisions of shared files without a target
}

// planner follows where entries are while the ops run.
type planner struct {
	ctx       context.Context
	d         api.Drive
	goal      goal
	targets   map[string]*target
	at        map[string]place       // entries looked at so far
	holders   map[string]string      // who is at parent and folded name, for places looked at
	listed    map[string]bool        // folders whose holders are all known
	seen      map[string]bool        // targets that can be reached before any op
	contained map[string][]api.Entry // what folders that may go away hold
	settled   map[string]bool        // files whose content is planned
	stays     map[string]bool        // targets that are left as they are
	aside     map[string]bool        // targets that were moved out of the way
	top       string                 // the id of the folder in goal.prefix
	turned    bool                   // a target was found to go away instead
	trash     map[string]bool        // what is in the trash, once asked for
	out       planned
}

type place struct {
	exists       bool
	parent, name string
	rev          int64 // when it was deleted
}

func plan(ctx context.Context, d api.Drive, g goal) (planned, error) {
	p := &planner{ctx: ctx, d: d, goal: g, targets: map[string]*target{}, at: map[string]place{api.RootID: {exists: true}}, holders: map[string]string{},
		listed: map[string]bool{}, seen: map[string]bool{}, stays: map[string]bool{}, settled: map[string]bool{}, contained: map[string][]api.Entry{}, aside: map[string]bool{}}
	p.out = planned{done: map[string]Step{}, deletedWith: map[string]string{}, left: []Step{}, along: map[string]int64{}}
	if g.prefix != "" {
		e, err := d.Stat(ctx, g.prefix)
		if err != nil && !isGone(err) {
			return planned{}, err
		}
		p.top = e.ID
	}
	for id := range g.stays {
		p.stays[id] = true
	}
	for _, t := range g.targets {
		if t.reason != "" {
			p.leave(t, t.reason)
			continue
		}
		if t.id == p.top {
			p.leave(t, "This access covers only what is in it.")
			continue
		}
		p.targets[t.id] = t
		p.put(t.id, place{t.now.exists, t.now.parent, t.now.name, t.rev})
	}
	if g.expect != nil && len(p.targets) == 1 {
		p.add(p.order()[0].id, *g.expect)
	}
	for _, t := range p.order() {
		now, err := p.path(t.id)
		if err != nil {
			return planned{}, err
		}
		if now != "" && t.missing {
			p.leave(t, unseen)
			continue
		}
		if now == "" && t.now.exists && g.prefix != "" {
			// A folder above it is gone. Only if that is in the trash is this too.
			id := t.now.parent
			for at, err := p.find(id); err == nil && at.exists; at, err = p.find(id) {
				id = at.parent
			}
			if in, err := p.deleted(id); err != nil {
				return planned{}, err
			} else if !in {
				p.leave(t, outside)
				continue
			}
		}
		if p.seen[t.id] = now != ""; now != "" {
			t.path = now
			if len(g.restored) > 0 {
				// path has just visited the live parents. A new file saved
				// after the restore did not come back with them.
				for id := t.now.parent; id != "" && !p.root(id); id = p.at[id].parent {
					if back := g.restored[id]; back > t.first {
						t.back = max(t.back, back)
					}
				}
			}
		}
	}
	if err := p.settle(); err != nil {
		return planned{}, err
	}
	// What is in a folder that goes away has to be right before it goes.
	if err := p.contents(true); err != nil {
		return planned{}, err
	}
	if err := p.places(); err != nil {
		return planned{}, err
	}
	if err := p.contents(false); err != nil {
		return planned{}, err
	}
	// If the requested entry cannot go back, leave its descendants alone.
	// In particular, an exact restore must not empty an unrelated replacement
	// folder or revert files in the original folder at its new location.
	if g.rootID != "" && p.stays[g.rootID] {
		return planned{left: p.out.left}, nil
	}
	for id, step := range p.out.done {
		if t, ok := p.targets[id]; ok {
			p.out.back = max(p.out.back, t.back)
			step.Path = t.path
			p.out.done[id] = step
		}
	}
	for _, t := range p.order() {
		if len(t.kept) > 0 && t.want.exists {
			lines := t.keptLines()
			text := fmt.Sprintf("What is at line %s stays to keep later edits by %s.", lines, t.keptBy)
			if _, changed := p.out.done[t.id]; changed {
				text = "Only partly undone. " + text
			}
			p.out.left = append(p.out.left, Step{ID: t.id, Path: t.path, Action: Left, Lines: lines, Text: text})
		}
	}
	for _, c := range g.copies {
		if c.from.Entry.Kind == api.Folder {
			p.add(c.id(), api.Op{Kind: api.OpMkdir, Path: c.path})
		} else {
			mod := c.from.Entry.ModTime
			p.add(c.id(), api.Op{Kind: api.OpPut, Path: c.path, Content: &api.Content{Size: c.from.Entry.Size, Blocks: c.from.Blocks}, Exec: c.from.Entry.Exec, ModTime: &mod})
		}
		p.out.done[c.id()] = Step{ID: c.from.Entry.ID, Path: c.path, Action: Restored, Text: "The earlier version is here now, beside the current one."}
	}
	return p.out, nil
}

func (p *planner) leave(t *target, reason string) {
	if p.goal.rootID != "" && t.id != p.goal.rootID && t.want.exists {
		if p.goal.reserved == nil {
			p.goal.reserved = map[string]bool{}
		}
		p.goal.reserved[spot(t.want.parent, t.want.name)] = true
	}
	delete(p.targets, t.id)
	p.stays[t.id] = true
	p.out.left = append(p.out.left, Step{ID: t.id, Path: t.path, Action: Left, Text: reason})
}

func (p *planner) did(t *target, action Action, text string) {
	shared := action == Deleted && t.shared
	if shared {
		text = wasShared
	}
	p.out.done[t.id] = Step{ID: t.id, Path: t.path, Action: action, Text: text, SharedCreate: shared}
}

func (p *planner) add(id string, op api.Op) {
	if op.Path == "" {
		op.ID = id
	}
	p.out.ops = append(p.out.ops, op)
	p.out.owners = append(p.out.owners, id)
}

// order returns the targets that are left, by path.
func (p *planner) order() []*target {
	all := make([]*target, 0, len(p.targets))
	for _, t := range p.targets {
		all = append(all, t)
	}
	slices.SortFunc(all, func(a, b *target) int { return strings.Compare(a.path+"\x00"+a.id, b.path+"\x00"+b.id) })
	return all
}

// find returns where an entry is, also when a folder above it is deleted.
func (p *planner) find(id string) (place, error) {
	if at, ok := p.at[id]; ok {
		return at, nil
	}
	if id == "" {
		// History without an id is that of the whole drive.
		return place{}, api.Errorf(api.CodeInternal, "Undo lost track of a folder. Nothing was changed.")
	}
	e, err := p.d.StatID(p.ctx, id)
	if isGone(err) {
		var page api.ChangePage
		page, err = visibleHistory(p.ctx, p.d, api.HistoryOptions{ID: id, Limit: 1})
		e = api.Entry{Deleted: true, Rev: math.MaxInt64}
		if len(page.Changes) > 0 {
			e = page.Changes[0].Entry
		}
	}
	if err != nil {
		return place{}, err
	}
	p.put(id, place{!e.Deleted, e.Parent, e.Name, e.Rev})
	return p.at[id], nil
}

// path returns where an entry is once the ops so far have run, or "" if it or a
// folder above it is deleted.
func (p *planner) path(id string) (string, error) {
	var parts []string
	for !p.root(id) {
		at, err := p.find(id)
		if err != nil || !at.exists || len(parts) > 1000 {
			return "", err
		}
		parts = append(parts, at.name)
		id = at.parent
	}
	slices.Reverse(parts)
	return join(p.goal.prefix, strings.Join(parts, "/")), nil
}

// root reports whether an entry is the top of what the caller sees.
func (p *planner) root(id string) bool { return id == api.RootID || p.top != "" && id == p.top }

// fate is what becomes of a folder.
type fate int

const (
	lives   fate = iota
	goes         // one of the targets deletes it or a folder above it
	dead         // it is deleted already and stays so
	blocked      // a containing folder cannot return to its old place
)

// end is what becomes of a folder, and why.
type end struct {
	fate  fate
	since int64  // when it was last made or brought back if it goes, or deleted if it is dead
	id    string // the folder that is dead
	above string // the last target on the way there
}

func (p *planner) fate(id string) (e end, err error) {
	for range 1000 {
		if p.root(id) {
			return e, nil
		}
		// A skipped subfolder may still be live elsewhere. Do not restore
		// its descendants there. A blocked root cancels the whole plan above.
		if p.goal.rootID != "" && id != p.goal.rootID && p.stays[id] {
			return end{fate: blocked}, nil
		}
		if t, ok := p.targets[id]; ok {
			e.above = id
			if !t.want.exists {
				if e.fate = goes; e.since == 0 || t.born < e.since {
					e.since = t.born
				}
				id = t.now.parent
			} else {
				id = t.want.parent
			}
			continue
		}
		at, err := p.find(id)
		if err != nil || !at.exists {
			e.fate, e.since, e.id = dead, at.rev, id
			return e, err
		}
		// Without --exact, a replacement folder need not itself be a target.
		if p.goal.reserved != nil && p.goal.reserved[spot(at.parent, at.name)] {
			return end{fate: blocked}, nil
		}
		id = at.parent
	}
	return end{fate: dead}, nil
}

// deleted reports whether a folder that is gone is in the trash. With a prefix
// it may have moved out of sight.
func (p *planner) deleted(id string) (bool, error) {
	if p.goal.prefix == "" {
		return true, nil
	}
	if p.trash == nil {
		entries, err := all(p.ctx, p.d, api.ListOptions{Deleted: true})
		if err != nil {
			return false, err
		}
		p.trash = map[string]bool{}
		for _, e := range entries {
			p.trash[e.ID] = true
		}
	}
	return p.trash[id], nil
}

// settle drops targets that cannot be reached, until the rest fit together.
// Folders come first: whether one goes away decides what may happen in it.
func (p *planner) settle() error {
	for {
		changed := false
		for _, folders := range []bool{true, false} {
			for _, t := range p.order() {
				if folders != (t.kind == api.Folder && !t.want.exists) {
					continue
				}
				reason, err := p.obstacle(t)
				if err != nil {
					return err
				}
				if p.turned {
					p.turned, changed = false, true
				}
				if reason != "" {
					p.leave(t, reason)
					if changed = true; !folders {
						break
					}
				}
			}
			if changed {
				break
			}
		}
		if !changed {
			return nil
		}
	}
}

func (p *planner) obstacle(t *target) (string, error) {
	// If the original cannot return, do not clear its place or empty the
	// replacement folder. Use the same case folding as the holder check.
	if p.goal.reserved != nil && t.now.exists && p.goal.reserved[spot(t.now.parent, t.now.name)] {
		return "The entry that would replace it could not be restored.", nil
	}
	// Moving an entry out of a blocked folder changes that folder too.
	// Settle the move before letting an exact restore trim its contents.
	const blockedAbove = "A folder above it could not be restored."
	if p.goal.rootID != "" && len(p.stays) > 0 && t.now.exists && (!t.want.exists || t.now.parent != t.want.parent) {
		if from, err := p.fate(t.now.parent); err != nil || from.fate == blocked {
			return blockedAbove, err
		}
	}
	if t.want.exists {
		e, err := p.fate(t.want.parent)
		if err != nil {
			return "", err
		}
		switch {
		case e.fate == blocked:
			return blockedAbove, nil
		case e.fate == goes && t.others > e.since:
			return "The folder it was in goes away, but it holds someone else's work.", nil
		case e.fate == dead && e.above != "":
			// That one cannot go there either. It is settled first.
			return "", nil
		case e.fate == dead:
			inTrash, err := p.deleted(e.id)
			if err != nil {
				return "", err
			}
			if !inTrash {
				return "The folder it was in is not here any more.", nil
			}
			if e.since >= t.first || t.later != "" {
				return "The folder it was in is deleted.", nil
			}
			t.want.exists, t.born, p.turned = false, t.first, true
			return p.obstacle(t)
		}
		return "", nil
	}
	if t.kind != api.Folder {
		return "", nil
	}
	list := api.ListOptions{Recursive: true}
	var err error
	if list.Folder, err = p.path(t.id); err != nil {
		return "", err
	}
	if list.Folder == "" {
		// It is in a deleted folder. If that comes back, what counts is what was
		// in it when that was deleted.
		if e, err := p.fate(t.now.parent); err != nil || e.fate != lives {
			return "", err
		}
		if list.Folder, list.AsOf, err = p.lastSeen(t.id); err == errPartGone {
			return "What it held is not visible here.", nil
		} else if err != nil {
			return "", err
		}
	}
	inner, err := p.below(t.id, list)
	if err != nil {
		return "", err
	}
	for _, e := range inner {
		inner, ok := p.targets[e.ID]
		parent := e.Parent
		switch {
		case !ok && (e.Rev > t.born || p.stays[e.ID]):
		case ok && inner.want.exists && inner.others > t.born:
			parent = inner.want.parent
		default:
			continue
		}
		if holder, err := p.holding(parent); err != nil || holder == t.id {
			return "It holds " + e.Path + ", which stays.", err
		}
	}
	return "", nil
}

// below lists what is in a folder, once.
func (p *planner) below(id string, list api.ListOptions) ([]api.Entry, error) {
	if all, ok := p.contained[id]; ok {
		return all, nil
	}
	all := []api.Entry{}
	for {
		page, err := p.d.List(p.ctx, list)
		if err != nil && !isGone(err) {
			return nil, err
		}
		all = append(all, page.Entries...)
		if list.Cursor = page.Cursor; list.Cursor == "" {
			p.contained[id] = all
			return all, nil
		}
	}
}

// holding returns the closest folder that goes away with an entry in it, or "".
func (p *planner) holding(id string) (string, error) {
	for range 1000 {
		if p.root(id) {
			return "", nil
		}
		if t, ok := p.targets[id]; ok {
			if !t.want.exists {
				return id, nil
			}
			id = t.want.parent
			continue
		}
		at, err := p.find(id)
		if err != nil || !at.exists {
			return "", err
		}
		id = at.parent
	}
	return "", nil
}

// inside reports whether an entry will be a folder or below it in the end.
func (p *planner) inside(id, folder string) (bool, error) {
	for range 1000 {
		if id == folder {
			return true, nil
		}
		if p.root(id) {
			return false, nil
		}
		if t, ok := p.targets[id]; ok {
			if id = t.want.parent; !t.want.exists {
				id = t.now.parent
			}
			continue
		}
		at, err := p.find(id)
		if err != nil || !at.exists {
			return false, err
		}
		id = at.parent
	}
	return true, nil
}

func spot(parent, name string) string { return parent + "\x00" + names.Fold(name) }

// holder returns the entry at a place once the ops so far have run.
func (p *planner) holder(parent, name string) (string, error) {
	if !p.listed[parent] {
		p.listed[parent] = true
		list := api.ListOptions{}
		if parent != api.RootID {
			folder, err := p.d.StatID(p.ctx, parent)
			if list.Folder = folder.Path; isGone(err) {
				// It comes back with what it held.
				list.Folder, list.AsOf, err = p.lastSeen(parent)
			}
			if err == errPartGone {
				// The commit is refused if something is there.
				return "", nil
			} else if err != nil {
				return "", err
			}
		}
		for {
			page, err := p.d.List(p.ctx, list)
			if err != nil && !isGone(err) {
				return "", err
			}
			for _, e := range page.Entries {
				if _, known := p.at[e.ID]; !known {
					p.put(e.ID, place{true, e.Parent, e.Name, e.Rev})
				}
			}
			if list.Cursor = page.Cursor; list.Cursor == "" {
				break
			}
		}
	}
	return p.holders[spot(parent, name)], nil
}

func join(folder, name string) string { return strings.Trim(folder+"/"+name, "/") }

func (p *planner) put(id string, to place) {
	if was := p.at[id]; was.exists && p.holders[spot(was.parent, was.name)] == id {
		p.holders[spot(was.parent, was.name)] = ""
	}
	p.at[id] = to
	if to.exists {
		p.holders[spot(to.parent, to.name)] = id
	}
}

// places plans everything that creates, moves or deletes, in an order in which
// every step finds its place free.
func (p *planner) places() error {
	var pending []*target
	for _, t := range p.order() {
		if t.now.exists != t.want.exists || t.want.exists && (t.now.parent != t.want.parent || t.now.name != t.want.name) {
			pending = append(pending, t)
		}
	}
	for len(pending) > 0 {
		var waiting []*target
		for _, t := range pending {
			ok, err := p.step(t, pending)
			if err != nil {
				return err
			}
			if !ok {
				waiting = append(waiting, t)
			}
		}
		if len(waiting) == len(pending) {
			stepped, err := p.stepAside(waiting)
			if err != nil {
				return err
			}
			if !stepped {
				for _, t := range waiting {
					p.leave(t, "Something else has its place now. Rename that first, or restore this under another name.")
				}
				// Others may have counted on those.
				return p.again()
			}
		}
		pending = waiting
	}
	return nil
}

// again plans from the start with the targets that are left.
func (p *planner) again() error {
	g := p.goal
	g.targets, g.copies, g.stays = nil, nil, p.stays
	for _, t := range p.goal.targets {
		if _, ok := p.targets[t.id]; ok {
			g.targets = append(g.targets, t)
		}
	}
	next, err := plan(p.ctx, p.d, g)
	next.left = append(next.left, p.out.left...)
	p.out = next
	p.targets = nil
	return err
}

// lastSeen returns where an entry was, and when, before a folder above it was deleted.
func (p *planner) lastSeen(id string) (string, int64, error) {
	var seq int64
	seen := map[string]bool{"": true}
	for above := id; seq == 0; {
		if seen[above] {
			return "", 0, errPartGone
		}
		seen[above] = true
		// Not where the ops so far leave it, but where it is now.
		page, err := visibleHistory(p.ctx, p.d, api.HistoryOptions{ID: above, Limit: 1})
		if err != nil {
			return "", 0, err
		}
		if len(page.Changes) == 0 {
			return "", 0, errPartGone
		}
		if e := page.Changes[0].Entry; e.Deleted {
			seq = e.Rev - 1
		} else {
			above = e.Parent
		}
	}
	var parts []string
	seen = map[string]bool{"": true}
	for above := id; !p.root(above); {
		if seen[above] {
			return p.listedAt(id, seq)
		}
		seen[above] = true
		page, err := visibleHistory(p.ctx, p.d, api.HistoryOptions{ID: above, Before: seq + 1, Limit: 1})
		if err != nil {
			return "", 0, err
		}
		if len(page.Changes) == 0 {
			return "", 0, errPartGone
		}
		parts = append(parts, page.Changes[0].Entry.Name)
		above = page.Changes[0].Entry.Parent
	}
	slices.Reverse(parts)
	return join(p.goal.prefix, strings.Join(parts, "/")), seq, nil
}

// listedAt is lastSeen for an entry that left what the token covers and came
// back inside another folder. Its own history does not say where.
func (p *planner) listedAt(id string, seq int64) (string, int64, error) {
	had, err := all(p.ctx, p.d, api.ListOptions{Folder: p.goal.prefix, Recursive: true, AsOf: seq})
	if err != nil && !isGone(err) {
		return "", 0, err
	}
	for _, e := range had {
		if e.ID == id {
			return e.Path, seq, nil
		}
	}
	return "", 0, errPartGone
}

var errPartGone = api.Errorf(api.CodeNotFound, "A part of the history that this needs is gone.")

const (
	wasNew    = "It was not there before, so it goes to the trash."
	wasShared = "Another save also requested this file. It goes to the trash for everyone."
)

// takeShared lists the files another save requested that go to the trash with
// a folder. In a folder that came back they have no change to undo themselves.
func (p *planner) takeShared(folder, from string) error {
	if len(p.goal.undoes) == 0 {
		return nil
	}
	var files []api.Entry
	for _, e := range p.contained[folder] {
		if e.Kind != api.File || p.targets[e.ID] != nil {
			continue
		}
		at, err := p.path(e.Parent)
		if err != nil {
			return err
		}
		if at != "" && names.Within(at, from) {
			files = append(files, e)
		}
	}
	shared := make([]bool, len(files))
	if err := each(p.ctx, len(files), func(ctx context.Context, i int) error {
		page, err := visibleHistory(ctx, p.d, api.HistoryOptions{ID: files[i].ID, ForUndo: true, Limit: 1})
		if err != nil {
			return err
		}
		shared[i] = len(page.Changes) > 0 && page.Changes[0].SharedCreate
		return nil
	}); err != nil {
		return err
	}
	for i, e := range files {
		if shared[i] {
			p.out.done[e.ID] = Step{ID: e.ID, Path: e.Path, Action: Deleted, Text: wasShared, SharedCreate: true}
			p.out.deletedWith[e.ID], p.out.along[e.ID] = folder, e.Rev
		}
	}
	return nil
}

// step plans one entry if it can go to its place now.
func (p *planner) step(t *target, pending []*target) (bool, error) {
	from, err := p.path(t.id)
	if err != nil {
		return false, err
	}
	if !t.want.exists {
		if from == "" {
			// Its folder may come back first, and then it has to go.
			if e, err := p.fate(t.now.parent); err != nil || e.fate == lives {
				return false, err
			}
			p.put(t.id, place{})
			if p.seen[t.id] {
				// The first missing parent went away on its own or with a folder above it.
				parent := t.now.parent
				for p.at[parent].exists {
					parent = p.at[parent].parent
				}
				p.out.deletedWith[t.id] = cmp.Or(p.out.deletedWith[parent], parent)
				p.did(t, Deleted, wasNew)
			}
			return true, nil
		}
		if t.kind == api.Folder {
			for _, other := range pending {
				if other == t || !other.want.exists {
					continue
				}
				if inside, err := p.inside(other.want.parent, t.id); err != nil || inside {
					return false, err
				}
				if at, err := p.path(other.id); err != nil || at != "" && names.Within(at, from) {
					return false, err
				}
			}
			if err := p.takeShared(t.id, from); err != nil {
				return false, err
			}
			p.add(t.id, api.Op{Kind: api.OpDelete, Base: p.goal.seq})
			p.put(t.id, place{})
			p.did(t, Deleted, wasNew)
			return true, nil
		}
		p.add(t.id, api.Op{Kind: api.OpDelete, Base: t.rev})
		p.put(t.id, place{})
		p.did(t, Deleted, wasNew)
		return true, nil
	}
	folder, err := p.path(t.want.parent)
	if err != nil || folder == "" && !p.root(t.want.parent) {
		return false, err
	}
	if from != "" && names.Within(folder, from) {
		return false, nil
	}
	if held, err := p.holder(t.want.parent, t.want.name); err != nil || held != "" && held != t.id {
		return false, err
	}
	to := join(folder, t.want.name)
	if from != "" {
		p.add(t.id, api.Op{Kind: api.OpMove, Base: t.rev, To: to, Folder: t.want.parent})
		t.path = to
		if t.want.content.cid == t.now.content.cid && t.want.exec == t.now.exec {
			p.did(t, Moved, "It goes back here from "+from+".")
		} else if step, ok := p.out.done[t.id]; ok {
			p.did(t, step.Action, step.Text+" It goes back here from "+from+".")
		}
	} else {
		op := api.Op{Kind: api.OpRestore, Base: t.rev, To: to, Folder: t.want.parent}
		if t.kind == api.File && t.want.content.cid != t.now.content.cid && t.want.content.rev != 0 {
			op.RestoreRev, t.now.exec = t.want.content.rev, t.want.content.exec
		}
		p.add(t.id, op)
		t.path = to
		p.did(t, Restored, "It comes back from the trash.")
	}
	p.put(t.id, place{true, t.want.parent, t.want.name, t.rev})
	return true, nil
}

// stepAside breaks a circle, such as two files that swapped names, by moving
// one of them beside its place first.
func (p *planner) stepAside(waiting []*target) (bool, error) {
	for _, t := range waiting {
		if !t.want.exists || !t.now.exists || p.aside[t.id] {
			continue
		}
		p.aside[t.id] = true
		folder, err := p.path(t.want.parent)
		if err != nil {
			return false, err
		}
		from, err := p.path(t.id)
		if err != nil {
			return false, err
		}
		beside := t.want
		if from == "" {
			continue
		}
		if folder == "" && !p.root(t.want.parent) || names.Within(folder, from) {
			beside = t.now
		}
		// A folder that goes away has to be empty of what stays first.
		for id := beside.parent; !p.root(id); {
			at, err := p.find(id)
			if err != nil {
				return false, err
			}
			if goes, ok := p.targets[id]; ok && !goes.want.exists {
				beside.parent = at.parent
			}
			id = at.parent
		}
		if folder, err = p.path(beside.parent); err != nil {
			return false, err
		}
		name := "moving " + t.id
		if taken, err := p.holder(beside.parent, name); err != nil {
			return false, err
		} else if taken != "" {
			continue
		}
		p.add(t.id, api.Op{Kind: api.OpMove, Base: t.rev, To: join(folder, name), Folder: beside.parent})
		p.put(t.id, place{true, beside.parent, name, t.rev})
		return true, nil
	}
	return false, nil
}

// contents plans what files hold.
func (p *planner) contents(alive bool) error {
	for _, t := range p.order() {
		if t.kind != api.File || !t.want.exists || alive && !t.now.exists || p.settled[t.id] {
			continue
		}
		have := t.now.content.cid
		if !t.now.exists && t.want.content.rev != 0 {
			have = t.want.content.cid
		}
		if have == t.want.content.cid && t.want.exec == t.now.exec {
			continue
		}
		path, err := p.path(t.id)
		if err != nil {
			return err
		}
		if path == "" {
			// It is in a folder that comes back, and is looked at again then.
			continue
		}
		p.settled[t.id] = true
		t.path = path
		switch {
		case t.want.content.rev != 0 && t.want.exec == t.want.content.exec:
			p.add(t.id, api.Op{Kind: api.OpRestore, Base: t.rev, RestoreRev: t.want.content.rev})
		case t.want.content.rev != 0:
			m, err := p.d.Manifest(p.ctx, t.id, t.want.content.rev)
			if isGone(err) {
				p.leave(t, "Its earlier version is gone for good.")
				return p.again()
			} else if err != nil {
				return err
			}
			p.add(t.id, api.Op{Kind: api.OpPut, Base: t.rev, Content: &api.Content{Size: m.Entry.Size, Blocks: m.Blocks}, Exec: t.want.exec, ModTime: &m.Entry.ModTime})
		case p.goal.dry:
			p.add(t.id, api.Op{Kind: api.OpPut, Base: t.rev, Exec: t.want.exec})
		default:
			body, err := api.Upload(p.ctx, p.d, strings.NewReader(string(t.want.content.data)))
			if err != nil {
				return err
			}
			p.add(t.id, api.Op{Kind: api.OpPut, Base: t.rev, Content: body, Exec: t.want.exec})
		}
		switch {
		case !t.now.exists:
		case len(t.kept) > 0:
			p.did(t, Merged, fmt.Sprintf("Part of the change is taken out. Later edits by %s stay.", t.later))
		case t.merged:
			p.did(t, Merged, fmt.Sprintf("The change is taken out. Later edits by %s stay.", t.later))
		default:
			p.did(t, Reverted, "It gets its earlier content back.")
		}
	}
	return nil
}
