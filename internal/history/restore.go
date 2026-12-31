package history

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// At returns the seq of the last commit made up to a moment, 0 if there was none.
// Times can go back when a clock was put right, so it looks from the newest.
func At(ctx context.Context, d api.Drive, when time.Time) (int64, error) {
	for opt := (api.HistoryOptions{Until: &when, Limit: 1}); ; {
		page, err := d.History(ctx, opt)
		if err != nil {
			return 0, err
		}
		for _, c := range page.Changes {
			if !c.Time.After(when) {
				return c.Seq, nil
			}
		}
		if !page.More {
			return 0, nil
		}
		if page.Next <= 0 || opt.Before != 0 && page.Next >= opt.Before {
			return 0, fmt.Errorf("The server did not go back in the history.")
		}
		opt.Before = page.Next
		if len(page.Changes) > 0 {
			// An older server ignored Until. Read full pages from here on.
			opt.Limit = 0
		}
	}
}

// ErrFolderRevision means a folder snapshot needs a commit, not a file revision.
var ErrFolderRevision = api.Errorf(api.CodeInvalid, "A revision is for a file. To copy a folder, give a moment and another place.")

// Moment asks for a file or folder as it was.
type Moment struct {
	Path string `json:"path"`            // where it is, or was then
	Rev  int64  `json:"rev,omitempty"`   // a revision of a file
	ID   string `json:"id,omitempty"`    // which of several that were deleted there
	AsOf int64  `json:"as_of,omitempty"` // or how the drive was after this seq
	To   string `json:"to,omitempty"`    // put it there and leave what is there now alone
	// Exact also deletes what was added to a folder since.
	Exact bool `json:"exact,omitempty"`
}

// Restore brings back a deleted file or folder, an earlier revision of a file,
// or a folder as it was at a moment. Nothing is lost: what it replaces stays in
// the history.
func Restore(ctx context.Context, d api.Drive, m Moment, o Options) (Result, error) {
	var err error
	if m.Path != "" || m.AsOf == 0 {
		if m.Path, err = names.Clean(m.Path); err != nil {
			return Result{}, err
		}
	}
	if m.To != "" {
		if m.To, err = names.Clean(m.To); err != nil {
			return Result{}, err
		}
	}
	if o.Message == "" {
		o.Message = "Restore " + m.Path
		if m.Path == "" {
			o.Message = "Restore the drive"
		}
	}
	if m.Rev != 0 && m.AsOf != 0 {
		return Result{}, api.Errorf(api.CodeInvalid, "Give a revision or a moment, not both.")
	}
	if m.ID != "" && m.AsOf != 0 {
		return Result{}, api.Errorf(api.CodeInvalid, "Give an id or a moment, not both.")
	}
	var review *planReview
	if o.Review != nil {
		if m.AsOf == 0 || m.To != "" {
			return Result{}, api.Errorf(api.CodeInvalid, "A restore review needs a moment and restores in place.")
		}
		if !o.DryRun && *o.Review == "" {
			return Result{}, api.Errorf(api.CodeInvalid, "Send the review ID from the restore preview.")
		}
		review = &planReview{restore: &m, stale: api.Errorf(api.CodeStale, "This restore changed since the preview. Run it again to review it.")}
	}
	var seen *target
	return carryOut(ctx, d, o, func(ctx context.Context) (goal, error) {
		g, err := m.goal(ctx, d, review)
		var one *target // the entry that was asked for, when nothing else changes
		if err == nil && len(g.targets) == 1 && (g.targets[0].path == m.Path || g.targets[0].path == m.To) {
			one = g.targets[0]
		}
		if seen == nil {
			seen = one
		} else if one == nil || one.id != seen.id || one.rev != seen.rev || one.now.exists != seen.now.exists {
			return goal{}, changedMeanwhile(m.Path)
		}
		if err != nil || one == nil {
			return g, err
		}
		return g, guard(ctx, d, &g, one)
	})
}

func changedMeanwhile(path string) error {
	return api.Errorf(api.CodeStale, "%s was changed while it was being restored, so nothing was restored. Look at it and try again.", path)
}

// guard has the commit refused if the folder of a file that is there goes away:
// the file keeps its revision then.
func guard(ctx context.Context, d api.Drive, g *goal, t *target) error {
	folder, _ := names.Split(t.path)
	if t.kind != api.File || !t.now.exists || folder == "" || t.want.parent != t.now.parent {
		return nil
	}
	above, err := d.Stat(ctx, folder)
	if isGone(err) || err == nil && above.ID != t.now.parent {
		return changedMeanwhile(t.path)
	} else if err != nil {
		return err
	}
	g.expect = &api.Op{Kind: api.OpExpect, ID: above.ID, Path: above.Path}
	return nil
}

func (m Moment) goal(ctx context.Context, d api.Drive, review *planReview) (goal, error) {
	info, err := d.Info(ctx)
	if err != nil {
		return goal{}, err
	}
	if err := review.bind(info); err != nil {
		return goal{}, err
	}
	g := goal{seq: info.Seq, prefix: info.Prefix, review: review}
	if m.AsOf != 0 {
		return m.whole(ctx, d, g, info.Prefix != "" || info.Draft != "")
	}
	now, err := d.Stat(ctx, m.Path)
	switch {
	case isGone(err), err == nil && m.ID != "" && now.ID != m.ID:
		if now, err = m.trashed(ctx, d); err != nil {
			return goal{}, err
		}
	case err != nil:
		return goal{}, err
	case m.Rev == 0:
		return goal{}, api.Errorf(api.CodeInvalid, "%s is there. Say which earlier version to bring back.", m.Path)
	}
	if m.Rev != 0 && now.Kind == api.Folder && (m.To != "" || !now.Deleted) {
		return goal{}, ErrFolderRevision
	}
	changes, err := changesOf(ctx, d, now.ID, m.Rev)
	if err != nil {
		return goal{}, err
	}
	want, ok := last(changes, m.Rev)
	if !ok {
		return goal{}, api.Errorf(api.CodeNotFound, "%s has no version %d.", m.Path, m.Rev)
	}
	// A file revision selects the content. Keep the name and folder the
	// file has now, or had when it went to the trash.
	if !now.Deleted || m.Rev != 0 && now.Kind == api.File {
		want.parent, want.name = now.Parent, now.Name
	}
	t := &target{id: now.ID, kind: now.Kind, path: m.Path, rev: now.Rev, now: stateOf(now), want: want}
	if now.Deleted {
		t.now.content = want.content
		if latest, ok := last(changes, 0); ok {
			t.now.content = latest.content
		}
		if m.To == "" {
			if _, err := d.StatID(ctx, want.parent); want.parent != api.RootID && isGone(err) {
				folder, _ := names.Split(m.Path)
				above, err := d.Stat(ctx, folder)
				if err != nil {
					return goal{}, api.Errorf(api.CodeNotFound, "The folder %s is deleted too. Restore that first, or choose another place.", folder)
				}
				t.want.parent = above.ID
			}
		}
	}
	if m.To != "" {
		return m.beside(ctx, d, g, t)
	}
	g.targets = []*target{t}
	return g, nil
}

// last returns how an entry was at a revision, or before it was deleted.
func last(changes []api.Change, rev int64) (state, bool) {
	for _, c := range changes {
		if !c.Entry.Deleted && (rev == 0 || c.Entry.Rev == rev) {
			return stateOf(c.Entry), true
		}
	}
	return state{}, false
}

// shownGone is how many of the entries that were at a path a refusal lists.
const shownGone = 5

// WentAway is what was at a path when it was deleted.
func WentAway(ctx context.Context, d api.Drive, p string) ([]api.Gone, error) {
	page, err := d.List(ctx, api.ListOptions{Deleted: true, Gone: p})
	if err != nil || page.Gone != nil {
		return page.Gone, err
	}
	return goneBefore(ctx, d, p)
}

// trashed finds what to bring back at a path: the entry with m.ID, the one that
// has m.Rev, or else what was deleted there last. It never guesses. When that
// one went with a folder, or a commit deleted two, it names what there is.
// The Python client has the same rule.
func (m Moment) trashed(ctx context.Context, d api.Drive) (api.Entry, error) {
	gone, err := WentAway(ctx, d, m.Path)
	if err != nil {
		return api.Entry{}, err
	}
	if len(gone) == 0 {
		return api.Entry{}, api.Errorf(api.CodeNotFound, "There is no %s, and none in the trash.", m.Path)
	}
	switch {
	case m.ID != "":
		gone = slices.DeleteFunc(gone, func(g api.Gone) bool { return g.Entry.ID != m.ID })
		if len(gone) == 0 {
			return api.Entry{}, api.Errorf(api.CodeNotFound, "Nothing with the id %s was deleted at %s.", m.ID, m.Path)
		}
		return gone[0].Entry, nil
	case m.Rev != 0 && len(gone) == 1: // the caller checks that it has that version
		return gone[0].Entry, nil
	case m.Rev != 0:
		page, err := d.Changes(ctx, m.Rev-1, 1)
		if err != nil {
			return api.Entry{}, err
		}
		had := slices.DeleteFunc(slices.Clone(gone), func(g api.Gone) bool {
			return !slices.ContainsFunc(page.Changes, func(c api.Change) bool {
				return c.Entry.ID == g.Entry.ID && c.Entry.Rev == m.Rev && !c.Entry.Deleted
			})
		})
		if len(had) == 1 {
			return had[0].Entry, nil
		} else if len(had) == 0 {
			return api.Entry{}, api.Errorf(api.CodeNotFound, "%s has no version %d.", m.Path, m.Rev)
		}
		gone = had
	case gone[0].With == "" && (len(gone) == 1 || gone[1].Seq != gone[0].Seq):
		return gone[0].Entry, nil
	}
	return api.Entry{}, choose(m.Path, gone)
}

// choose refuses a restore that could mean several entries, and lists them on
// one line, as refusals are shown.
func choose(path string, gone []api.Gone) error {
	var b strings.Builder
	switch {
	case len(gone) == 1:
		fmt.Fprintf(&b, "%s was in %s when that was deleted. Restore that folder, or this one by its id:", path, gone[0].With)
	case gone[0].With != "" && gone[1].Seq != gone[0].Seq:
		fmt.Fprintf(&b, "%s was deleted more than once, the last time with the folder %s. Restore that folder, or one of these by its id:", path, gone[0].With)
	default:
		fmt.Fprintf(&b, "%s was deleted more than once. Restore one of these by its id:", path)
	}
	for i, g := range gone {
		if i == shownGone {
			fmt.Fprintf(&b, "; and %d older", len(gone)-i)
			break
		}
		if i > 0 {
			b.WriteString(";")
		}
		size := "a folder"
		if g.Entry.Kind == api.File {
			size = fmt.Sprintf("%d bytes", g.Entry.Size)
		}
		fmt.Fprintf(&b, " %s (%s, deleted %s by %s in commit %d", g.Entry.ID, size, g.Time.Local().Format("2006-01-02 15:04"), who(g.By), g.Seq)
		if g.With != "" {
			fmt.Fprintf(&b, " with %s", g.With)
		}
		b.WriteString(")")
	}
	return api.Errorf(api.CodeNotFound, "%s", b.String())
}

// goneBefore asks a server from before api.Gone. It cannot say what went with a
// folder, so a folder deleted since stands in the way.
func goneBefore(ctx context.Context, d api.Drive, path string) ([]api.Gone, error) {
	trash, err := all(ctx, d, api.ListOptions{Deleted: true})
	if err != nil {
		return nil, err
	}
	gone := []api.Gone{}
	var above api.Entry
	for _, e := range trash {
		if e.Path == path {
			gone = append(gone, api.Gone{Entry: e, Seq: e.Rev, By: e.Actor})
		} else if names.Within(path, e.Path) && e.Rev > above.Rev {
			above = e
		}
	}
	slices.SortFunc(gone, func(a, b api.Gone) int { return cmp.Compare(b.Seq, a.Seq) })
	if above.ID != "" && (len(gone) == 0 || above.Rev >= gone[0].Seq) {
		return nil, api.Errorf(api.CodeNotFound, "%s may have been in %s when that was deleted, and this server is too old to tell. Restore that folder, or update the server.", path, above.Path)
	}
	return gone, nil
}

// beside turns a restore into a copy at another place.
func (m Moment) beside(ctx context.Context, d api.Drive, g goal, t *target) (goal, error) {
	if t.now.exists || t.kind == api.File {
		if t.kind != api.File {
			return g, api.Errorf(api.CodeInvalid, "%s is there. Only a file or something deleted can be restored to another place.", m.Path)
		}
		body, err := d.Manifest(ctx, t.id, t.want.content.rev)
		if err != nil {
			return g, err
		}
		g.copies = []copied{{m.To, body}}
		return g, free(ctx, d, &g, m.To)
	}
	folder, name := names.Split(m.To)
	parent := api.RootID
	if folder != "" {
		e, err := d.Stat(ctx, folder)
		if err != nil {
			return g, api.Errorf(api.CodeNotFound, "There is no folder %s. Make it first.", folder)
		}
		parent = e.ID
	}
	t.want.parent, t.want.name = parent, name
	g.targets = []*target{t}
	if there, err := newOccupants(ctx, d).at(m.To); err != nil {
		return g, err
	} else if there != nil {
		t.path = m.To
		t.leave(there.Path + " is already there. Choose another place.")
	}
	return g, nil
}

// free gives up on copies whose place is taken.
func free(ctx context.Context, d api.Drive, g *goal, to string) error {
	there := newOccupants(ctx, d)
	if g.prefix != "" {
		// The folders above it are hidden and look free, but it is there.
		e, err := d.Stat(ctx, g.prefix)
		if err == nil {
			there.known[g.prefix] = &e
		} else if !isGone(err) {
			return err
		}
	}
	var rest []copied
	for _, c := range g.copies {
		e, err := there.at(c.path)
		if err != nil {
			return err
		}
		reason := ""
		switch {
		case e == nil:
			rest = append(rest, c)
		case e.Path != c.path:
			reason = e.Path + " is already there. Choose another place."
		case e.Kind != c.from.Entry.Kind || e.CID != c.from.Entry.CID || e.Exec != c.from.Entry.Exec:
			reason = "Something else is there. Choose another place."
		}
		if reason != "" {
			g.targets = append(g.targets, (&target{id: c.from.Entry.ID, path: c.path}).leave(reason))
		}
	}
	g.copies = rest
	return nil
}

// occupants finds what keeps a path from being made, comparing names as the
// drive does: without regard to case.
type occupants struct {
	ctx     context.Context
	d       api.Drive
	folders map[string]map[string]api.Entry
	known   map[string]*api.Entry // answers so far
	asked   map[string]bool       // folders in which one path was looked up
}

func newOccupants(ctx context.Context, d api.Drive) occupants {
	return occupants{ctx, d, map[string]map[string]api.Entry{}, map[string]*api.Entry{}, map[string]bool{}}
}

// at returns what is at p, or what stands in the way of a folder above it, or
// nil if p is free.
func (o occupants) at(p string) (*api.Entry, error) {
	if _, err := names.Clean(p); err != nil {
		return nil, err
	}
	for above := p; above != ""; above, _ = names.Split(above) {
		if e, ok := o.known[above]; ok {
			if above == p || e == nil || e.Path != above || e.Kind != api.Folder {
				return e, nil
			}
			break
		}
	}
	e, err := o.look(p)
	if err == nil {
		o.known[p] = e
	}
	return e, err
}

func (o occupants) look(p string) (*api.Entry, error) {
	folder, name := names.Split(p)
	// A single path is cheaper to ask for than the listing of a large folder.
	if !o.asked[folder] {
		o.asked[folder] = true
		if e, err := o.d.Stat(o.ctx, p); !isGone(err) {
			return &e, err
		}
	}
	if folder != "" {
		above, err := o.at(folder)
		if err != nil || above == nil || above.Path != folder || above.Kind != api.Folder {
			return above, err
		}
	}
	held, ok := o.folders[folder]
	if !ok {
		entries, err := all(o.ctx, o.d, api.ListOptions{Folder: folder})
		if err != nil && !isGone(err) {
			return nil, err
		}
		held = map[string]api.Entry{}
		for _, e := range entries {
			_, last := names.Split(e.Path)
			held[names.Fold(last)] = e
		}
		o.folders[folder] = held
	}
	if e, ok := held[names.Fold(name)]; ok {
		return &e, nil
	}
	return nil, nil
}

// then lists what was at the path and in it, without all that was beside it.
func (m Moment) then(ctx context.Context, d api.Drive) ([]api.Entry, error) {
	list := api.ListOptions{Folder: m.Path, AsOf: m.AsOf, Recursive: true}
	if m.Path == "" {
		return all(ctx, d, list)
	}
	var top, inside []api.Entry
	var gone error // it was a file, or was not there
	if err := each(ctx, 2, func(ctx context.Context, i int) (err error) {
		if i == 0 {
			if inside, err = all(ctx, d, list); isGone(err) {
				gone, err = err, nil
			}
			return err
		}
		folder, _ := names.Split(m.Path)
		for list := (api.ListOptions{Folder: folder, AsOf: m.AsOf}); ; {
			page, err := d.List(ctx, list)
			if err != nil {
				return err
			}
			for _, e := range page.Entries {
				if e.Path == m.Path {
					top = []api.Entry{e}
					return nil
				}
			}
			if list.Cursor = page.Cursor; list.Cursor == "" {
				return nil
			}
		}
	}); err != nil {
		return nil, err
	}
	if len(top) > 0 && top[0].Kind == api.Folder && gone != nil {
		return nil, gone
	}
	return append(top, inside...), nil
}

// sight is what a listing or the change feed tells about an entry.
type sight struct {
	now  api.Entry
	held content // before it was deleted
}

// few entries are asked about one by one, all in one round.
var few = 8

// sights finds how entries of an earlier listing are now, for as many as it can
// without reading much more than the history of each one would take.
func sights(ctx context.Context, d api.Drive, m Moment, seq int64, was []api.Entry, limited bool) (map[string]sight, error) {
	seen := map[string]sight{}
	most := 2 * len(was)
	// With limited access the history can say that an entry had left its folder
	// for a while, which neither a listing nor the feed does.
	if limited || len(was) <= few {
		return seen, nil
	}
	if seq-m.AsOf <= int64(most) {
		for _, e := range was {
			seen[e.ID] = sight{e, stateOf(e).content}
		}
		for after, read := m.AsOf, 0; ; {
			page, err := d.Changes(ctx, after, 0)
			if err != nil {
				return nil, err
			}
			for _, c := range page.Changes {
				if s, ok := seen[c.Entry.ID]; ok {
					if s.now = c.Entry; !c.Entry.Deleted {
						s.held = stateOf(c.Entry).content
					}
					seen[c.Entry.ID] = s
				}
			}
			if !page.More {
				return seen, nil
			}
			if read += len(page.Changes); read >= most || page.Next <= after {
				break
			}
			after = page.Next
		}
		clear(seen)
	}
	for list, read := (api.ListOptions{Folder: m.Path, Recursive: true}), 0; read < most; {
		list.Limit = min(api.MaxPage, most-read)
		page, err := d.List(ctx, list)
		if isGone(err) {
			break
		} else if err != nil {
			return nil, err
		}
		for _, e := range page.Entries {
			seen[e.ID] = sight{now: e}
		}
		read += len(page.Entries)
		if list.Cursor = page.Cursor; list.Cursor == "" {
			break
		}
	}
	return seen, nil
}

// whole aims for a file, a folder or the whole drive as it was after a seq.
func (m Moment) whole(ctx context.Context, d api.Drive, g goal, limited bool) (goal, error) {
	if m.AsOf == g.seq && m.To == "" {
		return g, nil
	} else if m.AsOf > g.seq {
		return g, api.Errorf(api.CodeNotFound, "There is no commit %d yet. The last one is %d.", m.AsOf, g.seq)
	}
	folder, _ := names.Split(m.Path)
	was, err := m.then(ctx, d)
	if isGone(err) {
		return g, api.Errorf(api.CodeNotFound, "There was no %s then.", m.Path)
	} else if err != nil {
		return g, err
	}
	if len(was) == 0 && m.Path != "" {
		return g, api.Errorf(api.CodeNotFound, "There was no %s then.", m.Path)
	}
	if m.To != "" {
		// Both put and mkdir make missing parents. Only empty folders
		// need a mkdir of their own.
		hasChildren := make(map[string]bool)
		for _, e := range was {
			hasChildren[e.Parent] = true
		}
		var ask []int
		for _, e := range was {
			if e.Kind != api.File && (e.Kind != api.Folder || hasChildren[e.ID]) {
				continue
			}
			body := api.Manifest{Entry: e}
			switch {
			case e.Kind != api.File:
			case limited || api.BlockCount(e.Size) > 1:
				// With limited access an entry can be listed there and not be
				// readable any more.
				ask = append(ask, len(g.copies))
			case e.Size > 0:
				body.Blocks = []string{e.CID} // see api.ContentID
			}
			g.copies = append(g.copies, copied{join(m.To, strings.TrimPrefix(strings.TrimPrefix(e.Path, m.Path), "/")), body})
		}
		if err := each(ctx, len(ask), func(ctx context.Context, i int) (err error) {
			from := &g.copies[ask[i]].from
			*from, err = d.Manifest(ctx, from.Entry.ID, from.Entry.Rev)
			return err
		}); err != nil {
			return g, err
		}
		return g, free(ctx, d, &g, m.To)
	}
	for i, e := range was {
		if e.Path != m.Path || e.Parent == api.RootID || e.Path == g.prefix {
			continue
		}
		// It goes where it was, also if that is another folder of the same name now.
		if above, err := d.Stat(ctx, folder); err == nil && above.Kind == api.Folder {
			was[i].Parent = above.ID
			continue
		} else if err != nil && !isGone(err) {
			return g, err
		}
		if above, err := d.StatID(ctx, e.Parent); err == nil {
			return g, api.Errorf(api.CodeInvalid, "The folder %s is at %s now. Restore that folder, or choose another place.", folder, above.Path)
		} else if !isGone(err) {
			return g, err
		}
		return g, api.Errorf(api.CodeNotFound, "The folder %s is deleted. Restore that first, or choose another place.", folder)
	}
	seen, err := sights(ctx, d, m, g.seq, was, limited)
	if err != nil {
		return g, err
	}
	targets := make([]*target, len(was))
	err = each(ctx, len(was), func(ctx context.Context, i int) error {
		e := was[i]
		is, ok := seen[e.ID]
		if !ok || e.Path == m.Path {
			page, err := visibleHistory(ctx, d, api.HistoryOptions{ID: e.ID, Limit: 1})
			if err != nil {
				return err
			}
			if len(page.Changes) == 0 {
				return nil
			}
			is = sight{now: page.Changes[0].Entry}
		}
		if is.now.Rev == e.Rev && is.now.Parent == e.Parent {
			return nil
		}
		t := &target{id: e.ID, kind: e.Kind, path: is.now.Path, rev: is.now.Rev, now: stateOf(is.now), want: stateOf(e)}
		if !t.now.exists && is.held.rev != 0 {
			t.now.content = is.held
		} else if !t.now.exists {
			changes, err := changesOf(ctx, d, e.ID, 0)
			if err != nil {
				return err
			}
			if latest, ok := last(changes, 0); ok {
				t.now.content = latest.content
			}
		}
		if !t.want.same(t.now) {
			targets[i] = t
		}
		return nil
	})
	if err != nil {
		return g, err
	}
	if g.prefix != "" {
		if err := outOfSight(ctx, d, targets); err != nil {
			return g, err
		}
	}
	g.rootID = api.RootID // restoring the whole visible drive needs no move at its root
	known := map[string]bool{}
	for _, e := range was {
		known[e.ID] = true
		if e.Path == m.Path && e.Path != g.prefix {
			g.rootID = e.ID
		}
	}
	g.targets = slices.DeleteFunc(targets, func(t *target) bool { return t == nil })
	if m.Exact {
		is, err := m.held(ctx, d, g)
		if err != nil {
			return g, err
		}
		if g.prefix != "" {
			g.targets = cameBack(g.targets, was, is)
		}
		is = slices.DeleteFunc(is, func(e api.Entry) bool {
			had := known[e.ID]
			known[e.ID] = true
			return had
		})
		before := make([]bool, len(is)) // it was there then, maybe in the trash
		if m.Path != g.prefix {
			if err := each(ctx, len(is), func(ctx context.Context, i int) error {
				page, err := visibleHistory(ctx, d, api.HistoryOptions{ID: is[i].ID, Before: m.AsOf + 1, Limit: 1})
				// What came along in a folder has no change that the token sees.
				before[i] = len(page.Changes) > 0 || g.prefix != "" && is[i].Rev <= m.AsOf
				return err
			}); err != nil {
				return g, err
			}
		}
		elsewhere := map[string]api.Entry{} // what was anywhere then
		if slices.Contains(before, true) {
			everything, err := all(ctx, d, api.ListOptions{AsOf: m.AsOf, Recursive: true})
			if err != nil {
				return g, err
			}
			for _, e := range everything {
				elsewhere[e.ID] = e
			}
		}
		for _, e := range is {
			// All that is new goes, so nothing in it can hold it back.
			t := &target{id: e.ID, kind: e.Kind, path: e.Path, rev: e.Rev, now: stateOf(e), born: math.MaxInt64}
			if then, ok := elsewhere[e.ID]; ok {
				// It came from elsewhere and goes back there, unless it was in the trash.
				t.want = stateOf(then)
			}
			if !t.want.same(t.now) {
				g.targets = append(g.targets, t)
			}
		}
	}
	return g, nil
}

// cameBack corrects targets by a listing. An entry can leave what the token
// covers and come back inside another folder, and its own history as the token
// sees it says neither that it came back nor what changed meanwhile.
func cameBack(targets []*target, was, is []api.Entry) []*target {
	then := map[string]api.Entry{}
	for _, e := range was {
		then[e.ID] = e
	}
	byID := map[string]*target{}
	for _, t := range targets {
		byID[t.id] = t
	}
	for _, e := range is {
		old, ok := then[e.ID]
		if !ok {
			continue
		}
		t := byID[e.ID]
		if t == nil {
			t = &target{id: e.ID, kind: e.Kind, want: stateOf(old)}
			byID[e.ID] = t
			targets = append(targets, t)
		}
		if e.Rev >= t.rev {
			t.path, t.rev, t.now, t.reason = e.Path, e.Rev, stateOf(e), ""
		}
	}
	return slices.DeleteFunc(targets, func(t *target) bool { return t.want.same(t.now) })
}

// held lists what is in the folder now, and what comes back into it with folders
// that were moved away or deleted.
func (m Moment) held(ctx context.Context, d api.Drive, g goal) ([]api.Entry, error) {
	is, err := all(ctx, d, api.ListOptions{Folder: m.Path, Recursive: true})
	if err != nil && !isGone(err) {
		return nil, err
	}
	p := &planner{ctx: ctx, d: d, goal: g}
	if g.prefix != "" {
		top, err := d.Stat(ctx, g.prefix)
		if err != nil {
			return nil, err
		}
		p.top = top.ID
	}
	for _, t := range g.targets {
		if t.kind != api.Folder || t.reason != "" {
			continue
		}
		list := api.ListOptions{Recursive: true}
		if now, err := d.StatID(ctx, t.id); err == nil {
			list.Folder = now.Path
		} else if !isGone(err) {
			return nil, err
		} else if list.Folder, list.AsOf, err = p.lastSeen(t.id); err == errPartGone {
			continue
		} else if err != nil {
			return nil, err
		}
		had, err := all(ctx, d, list)
		if err != nil && !isGone(err) {
			return nil, err
		}
		out := make([]bool, len(had)) // taken out since
		if list.AsOf != 0 {
			if err := each(ctx, len(had), func(ctx context.Context, i int) error {
				page, err := visibleHistory(ctx, d, api.HistoryOptions{ID: had[i].ID, Limit: 1})
				out[i] = len(page.Changes) == 0 || page.Changes[0].Entry.Rev != had[i].Rev
				return err
			}); err != nil {
				return nil, err
			}
		}
		for i, e := range had {
			if !out[i] {
				is = append(is, e)
			}
		}
	}
	return is, nil
}

func all(ctx context.Context, d api.Drive, list api.ListOptions) ([]api.Entry, error) {
	var found []api.Entry
	for {
		page, err := d.List(ctx, list)
		if err != nil {
			return nil, err
		}
		found = append(found, page.Entries...)
		if list.Cursor = page.Cursor; list.Cursor == "" {
			return found, nil
		}
	}
}
