package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// story is what someone limited to a folder may know of a commit that moved,
// deleted or restored folders, or changed an entry twice. A path from the middle
// of such a commit can be one that the folder has only before or after it. So
// what counts is whether an entry is below the folder, not what its path says.
type story struct {
	tells map[int64]telling // by the place of a change in its commit
	gone  map[string]string // entries that went away and that the caller saw until then, with the last path of deleted ones
	lost  bool              // it was too much to tell, so all the caller learns is to list their folder again
}

// telling is how the caller learns of one change. Without a kind they do not.
type telling struct {
	kind       api.OpKind
	path, from string
	left       bool // the entry is somewhere else now
	old        bool // tell what it was before the commit, not what became of it elsewhere
	folder     bool // it is about the caller's folder, which a folder above it took along
}

// How many changes the stories that one question needs may keep.
const maxStory = 100_000

// How much work one story may take. A step is one look at an entry, and one that
// has to be read from the database counts as readSteps.
const (
	maxSteps  = 10_000_000
	readSteps = 20
)

var errLong = errors.New("too much work to tell a commit")

// meter stops the work on a story when it is too much, or nobody waits for it.
type meter struct {
	ctx        context.Context
	left, seen int
}

func (m *meter) spend(steps int) error {
	if m == nil {
		return nil
	}
	if m.left -= steps; m.left < 0 {
		return errLong
	}
	if m.seen += steps; m.seen < 1000 {
		return nil
	}
	m.seen = 0
	return m.ctx.Err()
}

// step is one change of a commit. from and to are where the entry was below the
// caller's folder, if it was there.
type step struct {
	n        int64
	op       api.OpKind
	fresh    bool // the entry is new in this commit
	node     node
	from, to string
	pre, got standing
	lapsed   bool // it leaves a folder that the caller has to list again to know what is in it
}

// standing is where an entry is for the caller.
type standing int

const (
	nowhere standing = iota // new, or deleted
	indoors
	outdoors
)

// part is what a commit did to one entry.
type part struct {
	known         bool   // it existed before, if only in the trash
	was           string // where
	before, after bool   // the caller saw it then
	there         bool   // and not only in the trash
	clean         bool   // it never was where the caller sees nothing
	open          bool   // the caller may follow every step
	apart         bool   // the caller must not learn of it
	passed        bool   // it left with a folder above it, after a step of its own
	late          bool   // it came in with a folder above it, before its last step
	first, last   int
	left          int // the last step that began or ended inside, or -1
}

// story tells a commit to the caller, or returns nil when the path in each
// change is also where its entry was before the commit or is after it.
func (sc *scope) story(seq int64) (*story, error) {
	if err := sc.ctx.Err(); err != nil {
		return nil, err
	}
	if st, ok := sc.stories[seq]; ok {
		return st, nil
	}
	drive, err := sc.t.q.driveAt(sc.t.drive, seq)
	if err != nil {
		return nil, err
	}
	var one int
	mixed, err := sc.t.q.get(`SELECT 1 FROM changes WHERE drive = ? AND seq = ? AND `+isMixed+` LIMIT 1`,
		[]any{drive, seq}, &one)
	if err != nil {
		return nil, err
	}
	var st *story
	if mixed {
		if st, err = sc.tell(drive, seq); err != nil {
			return nil, err
		}
		if sc.told += len(st.tells); sc.told > maxStory {
			sc.stories, sc.told = nil, len(st.tells)
		}
	}
	if sc.stories == nil {
		sc.stories = map[int64]*story{}
	}
	sc.stories[seq] = st
	return st, nil
}

func (sc *scope) tell(drive, seq int64) (*story, error) {
	var steps []step
	if err := sc.t.q.each(`SELECT n, op, prev = 0, id, parent, name, kind, deleted FROM changes WHERE drive = ? AND seq = ? ORDER BY n`, []any{drive, seq}, func(rows *sql.Rows) (bool, error) {
		var s step
		err := rows.Scan(&s.n, &s.op, &s.fresh, &s.node.ID, &s.node.Parent, &s.node.Name, &s.node.Kind, &s.node.Deleted)
		steps = append(steps, s)
		return true, err
	}); err != nil {
		return nil, err
	}
	was, had, err := sc.at(seq - 1)
	if err != nil {
		return nil, err
	}
	now, has, err := sc.at(seq)
	if err != nil {
		return nil, err
	}
	outer := sc.meter // of the story of a later commit, which asks about this one
	sc.meter = &meter{ctx: sc.ctx, left: sc.budget}
	defer func() { sc.meter = outer }()
	old := sc.t.q.tree(sc.t.drive, seq-1).metered(sc.meter)
	parts, again, moved, err := sc.follow(steps, old, had, has, nil)
	for n := 0; err == nil && again && n < 20; n++ { // two are enough for nearly all
		parts, again, moved, err = sc.follow(steps, old, had, has, parts)
	}
	if errors.Is(err, errLong) || err == nil && again {
		return listAgain(steps, was, had, now, has), nil
	} else if err != nil {
		return nil, err
	}
	st := &story{tells: map[int64]telling{}, gone: map[string]string{}}
	for id, p := range parts {
		if p.open && !p.after {
			st.gone[id] = ""
		}
	}
	for i, s := range steps {
		tell := telling{}
		if s.node.ID != sc.folder {
			top := was
			if i >= moved && has || !had {
				top = now
			}
			tell = parts[s.node.ID].tell(s, i, top)
		}
		if i == moved && tell.kind == "" {
			tell = telling{path: now, folder: true}
			own := parts[sc.folder]
			switch {
			case !had && has:
				if tell.kind = api.OpRestore; own != nil && !own.known {
					tell.kind = api.OpMkdir
				}
			case had && !has:
				tell.kind, tell.path = api.OpDelete, was
			case was != now:
				tell.kind, tell.from = api.OpMove, was
			case had && has && own != nil && !own.clean:
				tell.kind = api.OpRestore // it was deleted for a moment
			}
		}
		st.tells[s.n] = tell
		if p := parts[s.node.ID]; p.open && !p.after && tell.kind == api.OpDelete {
			st.gone[s.node.ID] = tell.path
		}
	}
	return st, nil
}

// listAgain is the story of a commit that is too much to tell. It says that the
// caller's folder was restored, which clients answer by listing it, and also that
// it moved if it did. Neither needs more of the commit than where the folder was.
func listAgain(steps []step, was string, had bool, now string, has bool) *story {
	st := &story{tells: map[int64]telling{}, lost: true}
	if !had && !has {
		return st
	}
	// History finds changes of folders, whatever it is asked about.
	var at []int64
	for _, folders := range []bool{true, false} {
		for _, s := range steps {
			if len(at) < 2 && folders == (s.node.Kind == api.Folder && s.op != api.OpMkdir) {
				at = append(at, s.n)
			}
		}
	}
	slices.Sort(at)
	tell := telling{kind: api.OpRestore, path: now, folder: true}
	if !has {
		tell.path, tell.old = was, true
	}
	st.tells[at[0]] = tell
	if had && has && was != now && len(at) > 1 {
		st.tells[at[1]] = telling{kind: api.OpMove, path: now, from: was, folder: true}
	}
	return st
}

// tell says how the caller learns of a step, whose folder is at top then.
func (p *part) tell(s step, i int, top string) telling {
	from, to := top+"/"+s.from, top+"/"+s.to
	switch {
	case p.open || p.before && p.after:
		switch {
		case s.got == indoors && (s.pre == outdoors || s.lapsed && s.op == api.OpMove):
			return telling{kind: api.OpRestore, path: to}
		case s.got == indoors && s.op == api.OpMove:
			return telling{kind: s.op, path: to, from: from}
		case s.got == indoors:
			return telling{kind: s.op, path: to}
		case s.pre == indoors:
			return telling{kind: api.OpDelete, path: from, left: s.got == outdoors}
		}
	case p.there && s.node.Kind == api.File && i == p.first && s.pre == indoors, p.there && s.node.Kind == api.Folder && i == p.left:
		// What stays has left the folder by then. If an entry only went with a
		// folder above it, that one tells.
		return telling{kind: api.OpDelete, path: p.was, left: true, old: true}
	case p.after && i == p.last && s.got == indoors:
		// If it is not inside yet, it comes with a folder.
		kind := api.OpRestore // of a folder also if it is new, as it can bring others along
		if !p.known && s.node.Kind == api.File {
			kind = api.OpPut
		}
		return telling{kind: kind, path: to}
	}
	return telling{}
}

// follow goes through a commit and notes in each step whether its entry was
// inside. moved is the last step that gave the caller's folder another place, or
// -1. How a folder ends can matter for an earlier step: then it has to go through
// again, with the parts it found.
func (sc *scope) follow(steps []step, old *tree, had, has bool, ends map[string]*part) (parts map[string]*part, again bool, moved int, err error) {
	// Every pass starts at the same commit. Share the stored nodes, but let
	// put allocate fresh entries and names on this pass's copy alone.
	t := *old
	parts, moved = map[string]*part{}, -1
	away := map[string]bool{} // folders of which the caller's list has a gap for now
	var components []string
	// stand says where an entry is, and whether it and the folders above it are there.
	stand := func(i int, id string) (string, standing, bool, error) {
		components = components[:0]
		alive := true
		for id != sc.folder {
			n, ok, err := t.node(id)
			if err != nil || !ok {
				return "", outdoors, false, err
			}
			if alive = alive && !n.Deleted; ends[id].strange(i) {
				return "", outdoors, alive, nil
			}
			if i < len(steps) { // The final walk only needs to know whether the entry is inside and alive.
				components = append(components, n.Name)
			}
			if id = n.Parent; id == api.RootID {
				return "", outdoors, alive, nil
			}
		}
		slices.Reverse(components)
		return strings.Join(components, "/"), indoors, alive, nil
	}
	for i := range steps {
		s := &steps[i]
		id := s.node.ID
		holds := false // the caller's folder
		if s.node.Kind == api.Folder {
			if holds, err = t.below(sc.folder, id); err != nil {
				return nil, false, 0, err
			}
		}
		p := parts[id]
		first := p == nil && s.fresh
		if first {
			p = &part{first: i, left: -1, clean: true}
			parts[id] = p
		} else if p == nil {
			p = &part{first: i, left: -1}
			parts[id] = p
			var died int64
			if p.was, died, err = old.last(id); err != nil {
				return nil, false, 0, err
			}
			switch p.known = died >= 0; {
			case died > 0:
				p.before, err = sc.sawGo(id, died)
			case p.known && had:
				p.before, err = old.below(id, sc.folder)
				p.there = p.before
			}
			if err != nil {
				return nil, false, 0, err
			}
			p.clean = p.before || !p.known
		}
		p.last = i
		s.lapsed = false
		for up := s.node.ID; !first && len(away) > 0 && up != api.RootID && up != sc.folder; {
			n, ok, err := t.node(up)
			if err != nil {
				return nil, false, 0, err
			} else if !ok {
				break
			}
			up = n.Parent
			s.lapsed = s.lapsed || away[up]
		}
		if s.from, s.pre = "", nowhere; !first {
			rel, at, alive, err := stand(i, id)
			if err != nil {
				return nil, false, 0, err
			} else if alive {
				s.from, s.pre = rel, at
			}
		}
		t.put(s.node)
		if s.got = nowhere; s.node.Deleted {
			p.clean = p.clean && id != sc.folder
		} else if s.to, s.got, _, err = stand(i, id); err != nil {
			return nil, false, 0, err
		}
		p.clean = p.clean && s.pre != outdoors && s.got != outdoors
		if s.pre == indoors || s.got == indoors {
			p.left = i
		}
		if s.node.Kind == api.Folder && (s.pre == outdoors || s.got == outdoors || s.lapsed || s.op == api.OpRestore) {
			away[id] = true
		}
		if s.node.Kind == api.Folder && !holds {
			if holds, err = t.below(sc.folder, id); err != nil {
				return nil, false, 0, err
			}
		}
		if holds {
			moved = i
		}
	}
	for id, p := range parts {
		_, at, alive, err := stand(len(steps), id)
		if err != nil {
			return nil, false, 0, err
		}
		p.after = has && at == indoors && alive
		p.open = has && at == indoors && p.clean
		p.apart = !p.before && !p.after && !p.open && id != sc.folder
		p.passed = p.there && !p.after && !p.open && p.left >= 0 && steps[p.left].got == indoors
		p.late = p.after && !p.before && !p.open && (p.first < p.last || steps[p.last].pre == indoors)
		end := ends[id]
		again = again || p.apart && p.left >= 0 && (end == nil || !end.apart) || p.passed && (end == nil || !end.passed || end.left != p.left) || p.late && (end == nil || !end.late)
	}
	return parts, again, moved, nil
}

// strange reports whether the caller does not know a folder at a step though it
// may be inside: it is there only for a moment, its end was told before, or that
// it came is told later. Whatever is in it is not inside either, or its path
// would name the folder.
func (p *part) strange(i int) bool {
	return p != nil && (p.apart || p.passed && i > p.left || p.late && i < p.last)
}

// sawGo reports whether the caller saw an entry until a commit deleted it or a
// folder above it. What the commit brought there from elsewhere they never saw.
func (sc *scope) sawGo(id string, seq int64) (bool, error) {
	t := sc.t.q.tree(sc.t.drive, seq).metered(sc.meter)
	for id != api.RootID && id != sc.folder {
		n, ok, err := t.stored(id)
		if err != nil || !ok {
			return false, err
		}
		if n.Rev == seq {
			if saw, err := sc.sawDeleted(n); err != nil || !saw {
				return false, err
			}
		}
		if n.Deleted {
			return true, nil
		}
		id = n.Parent
	}
	return false, nil
}

// sawDeleted is sawGo for an entry that the commit in its rev changed.
func (sc *scope) sawDeleted(n node) (bool, error) {
	if sc.folder == "" {
		return true, nil
	}
	st, err := sc.story(n.Rev)
	if err != nil {
		return false, err
	}
	if st != nil {
		_, saw := st.gone[n.ID]
		return saw, nil
	}
	return sc.saw(n.Path, n.Rev-1)
}

// lastPath is where the caller saw an entry last that went away in the seq died
// at p. That path can be from the middle of the commit, and then name a folder
// above the caller's as it was never called before or after.
func (sc *scope) lastPath(id, p string, died int64) (string, error) {
	if sc.folder == "" || died <= 0 {
		return p, nil
	}
	n, running, err := sc.t.top(id)
	if err != nil || running {
		return p, err
	}
	st, err := sc.story(died)
	if err != nil || st == nil || st.gone[n.ID] == "" {
		return p, err
	}
	return st.gone[n.ID] + strings.TrimPrefix(p, n.Path), nil
}

// change is a change as this caller sees it: it depends on where the entry was
// before and after the whole commit.
func (sc *scope) change(r logged) (api.Change, bool, error) {
	c := api.Change{Seq: r.n.Rev, Kind: r.op, Entry: r.n.Entry, PrevRev: r.prev, Message: r.message, Undo: r.undo, Draft: r.draft, Past: r.past, Time: time.Unix(0, r.time).UTC()}
	if r.op == api.OpMove {
		c.From = r.was
	}
	if sc.folder == "" {
		return c, true, nil
	}
	if !r.single || r.n.Kind == api.Folder && r.op != api.OpMkdir {
		if st, err := sc.story(r.n.Rev); err != nil {
			return c, false, err
		} else if st != nil {
			c, ok, err := sc.retell(c, st.tells[r.step])
			if st.lost {
				c.Message, c.Draft, c.Past, c.Undo = "", "", nil, false
			}
			return c, ok, err
		}
	}
	before, err := sc.saw(r.was, r.n.Rev-1)
	if err != nil {
		return c, false, err
	}
	after := false
	if !r.n.Deleted {
		if after, err = sc.saw(r.n.Path, r.n.Rev); err != nil {
			return c, false, err
		}
	}
	switch {
	case before && !after && !r.n.Deleted:
		leave(&c, r.was)
	case r.op == api.OpMove && after && !before:
		c.Kind, c.From = api.OpRestore, ""
	}
	return c, before || after, nil
}

// leave makes a change that took an entry elsewhere look like its end.
func leave(c *api.Change, was string) {
	_, name := names.Split(was)
	c.Kind, c.From, c.Entry.Path, c.Entry.Name, c.Entry.Parent, c.Entry.Deleted = api.OpDelete, "", was, name, "", true
}

func (sc *scope) retell(c api.Change, tell telling) (api.Change, bool, error) {
	if tell.kind == "" {
		return c, false, nil
	}
	if tell.old || tell.folder {
		id, seq, actor := c.Entry.ID, c.Seq, c.Entry.Actor
		if tell.folder {
			id = sc.folder
		}
		old, _, err := sc.t.q.tree(sc.t.drive, seq-1).stored(id)
		if err != nil {
			return c, false, err
		}
		c.PrevRev, c.Entry = old.Rev, old.Entry
		if tell.folder {
			is, _, err := sc.t.q.tree(sc.t.drive, seq).stored(id)
			if err != nil {
				return c, false, err
			}
			if !tell.old && (tell.kind != api.OpDelete || is.Deleted) {
				c.Entry = is.Entry
			}
			c.Entry.Deleted = tell.kind == api.OpDelete
		} else {
			c.Entry.Rev, c.Entry.Actor = seq, actor
		}
	}
	if tell.left {
		leave(&c, tell.path)
		return c, true, nil
	}
	c.Kind, c.Entry.Path, c.From = tell.kind, tell.path, tell.from
	return c, true, nil
}
