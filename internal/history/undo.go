package history

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/merge"
	"github.com/bonito-labs/drive/internal/names"
)

// Selection picks the changes to take back: some commits, or everything by a
// session or a person. Fields narrow each other.
type Selection struct {
	Seqs    []int64    `json:"seqs,omitempty"`
	Session string     `json:"session,omitempty"`
	User    string     `json:"user,omitempty"`  // user id
	Label   string     `json:"label,omitempty"` // label of the token
	Since   *time.Time `json:"since,omitempty"`
	Folder  string     `json:"folder,omitempty"` // only what is in this folder
}

// Options say how to change the drive.
type Options struct {
	DryRun  bool
	Message string
	Session string          // the agent session that asks
	Deletes api.DeleteGuard // what to do if this deletes a lot
	// Once stops an Undo that would repeat an earlier one of the same selection
	// after someone took that back. Set it when nobody has seen the plan.
	Once bool
	// Ask for a review ID on a dry run of Undo or an in-place Restore
	// at a moment. Pass the ID back to apply the plan. Undo also needs
	// the preview's Seqs in the selection.
	Review  *string
	Preview *UndoPreview // optional details for a person reviewing a dry run
}

// Undo takes the selected changes back and keeps every later change by others.
// Where a later change depends on a selected one, it leaves the file alone and
// says so. Undoing the commits it makes brings everything back.
func Undo(ctx context.Context, d api.Drive, s Selection, o Options) (Result, error) {
	if len(s.Seqs) == 0 && s.Session == "" && s.User == "" && s.Label == "" {
		return Result{}, api.Errorf(api.CodeInvalid, "Say which commits, session or person to undo.")
	}
	if s.Folder != "" {
		folder, err := names.Clean(s.Folder)
		if err != nil {
			return Result{}, err
		}
		s.Folder = folder
	}
	if o.Message == "" {
		o.Message = s.describe()
	}
	var review *planReview
	if o.Review != nil {
		if !o.DryRun && (*o.Review == "" || len(s.Seqs) == 0) {
			return Result{}, api.Errorf(api.CodeInvalid, "Send the review ID and commit numbers from the undo preview.")
		}
		review = &planReview{stale: changedUndo()}
	}
	if !o.DryRun {
		o.Preview = nil
		d = &reread{Drive: d}
	}
	if near, ok := d.(undoPlanner); ok && o.DryRun && o.Preview == nil {
		if r, ok, err := s.planNear(ctx, near, o); ok || err != nil {
			return r, err
		}
	}
	return carryOut(ctx, d, o, func(ctx context.Context) (goal, error) {
		g, err := s.goal(ctx, d, review, o.Preview)
		if err == nil && len(s.Seqs) == 0 {
			// Replan the same commits, even if the author or session keeps saving.
			s.Seqs = g.undoes
		}
		return g, err
	})
}

func (s Selection) describe() string {
	switch {
	case len(s.Seqs) == 1:
		return fmt.Sprintf("Undo commit %d", s.Seqs[0])
	case len(s.Seqs) > 1:
		return fmt.Sprintf("Undo %d commits", len(s.Seqs))
	case s.Session != "":
		return "Undo session " + s.Session
	}
	return "Undo recent changes"
}

// covers says whose saves the changes are. A session or a sign-in is all that
// the history knows of a writer, and several programs can share one.
func (s Selection) covers(changes []api.Change) string {
	var names []string
	for _, c := range changes {
		if name := who(c.Entry.Actor); !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	all := strings.Join(names, ", ")
	switch {
	case s.Session != "":
		return fmt.Sprintf("This covers every selected save in session %s by %s, even from other programs using the same folder or sign-in. They cannot be undone separately.", s.Session, all)
	case s.User != "" || s.Label != "":
		return fmt.Sprintf("This covers every selected save by %s through their folders and sign-ins, even from other programs using the same folder. They cannot be undone separately.", all)
	}
	return ""
}

// changes returns the selected changes.
func (s Selection) changes(ctx context.Context, d api.Drive) ([]api.Change, error) {
	people := map[string]bool{}
	// A narrow time window may still scan the writer's entire history.
	// Keep only matching runs, appending a full page at once when possible.
	collect := func(kept, changes []api.Change) []api.Change {
		start := 0
		for i := range changes {
			c := &changes[i]
			a := c.Entry.Actor
			if s.Session != "" && a.Session != s.Session || s.User != "" && a.User != s.User ||
				s.Label != "" && a.Label != s.Label || s.Since != nil && c.Time.Before(*s.Since) {
				kept = append(kept, changes[start:i]...)
				start = i + 1
				continue
			}
			people[a.User] = true
		}
		return append(kept, changes[start:]...)
	}
	var kept []api.Change
	if len(s.Seqs) > 0 {
		if len(s.Seqs) > api.MaxUndoes {
			return nil, tooMany()
		}
		pages := make([][]api.Change, len(s.Seqs))
		err := each(ctx, len(s.Seqs), func(ctx context.Context, i int) error {
			page, err := d.Changes(ctx, s.Seqs[i]-1, 1)
			if err != nil {
				return err
			}
			if len(page.Changes) == 0 || page.Changes[0].Seq != s.Seqs[i] {
				return api.Errorf(api.CodeNotFound, "There is no commit %d here.", s.Seqs[i])
			}
			pages[i] = page.Changes
			return nil
		})
		if err != nil {
			return nil, err
		}
		all := slices.Concat(pages...)
		kept = collect(all[:0], all)
	} else {
		for before := int64(0); ; {
			page, err := visibleHistory(ctx, d, api.HistoryOptions{Session: s.Session, User: s.User, Before: before})
			if err != nil {
				return nil, err
			}
			kept = collect(kept, page.Changes)
			// Commit numbers always go back. The clock may have been corrected.
			if !page.More {
				break
			}
			before = page.Next
		}
	}
	if s.Session != "" && len(people) > 1 {
		return nil, api.Errorf(api.CodeInvalid, "Several people used a session named %q. Say whose to undo.", s.Session)
	}
	if len(kept) == 0 {
		return nil, api.Errorf(api.CodeNotFound, "Nothing here was changed by that session or person in that time.")
	}
	return kept, nil
}

// ofDraft keeps what was done in a draft, when d is one. The rest of its
// history belongs to its drive.
func (s Selection) ofDraft(info api.DriveInfo, changes []api.Change) ([]api.Change, error) {
	if info.Draft == "" {
		return changes, nil
	}
	own := slices.DeleteFunc(changes, func(c api.Change) bool { return c.Seq <= info.Forked || c.Entry.Actor.User == "" })
	if len(own) == 0 || len(s.Seqs) > 0 && len(own) < len(changes) {
		return nil, api.Errorf(api.CodeInvalid, "That was done on the drive, not in this draft. Undo it there, then update the draft.")
	}
	return own, nil
}

func tooMany() error {
	return api.Errorf(api.CodeInvalid, "That is more than %d commits. Undo a part of them, such as the latest hours.", api.MaxUndoes)
}

// goal works out how the drive would look without the selected changes.
func (s Selection) goal(ctx context.Context, d api.Drive, review *planReview, preview *UndoPreview) (goal, error) {
	info, err := d.Info(ctx)
	if err != nil {
		return goal{}, err
	}
	if err := review.bind(info); err != nil {
		return goal{}, err
	}
	g := goal{seq: info.Seq, prefix: info.Prefix, review: review}
	changes, err := s.changes(ctx, d)
	if err != nil {
		return goal{}, err
	}
	if changes, err = s.ofDraft(info, changes); err != nil {
		return goal{}, err
	}
	g.scope = s.covers(changes)
	selected := &selected{
		d: d, seqs: map[int64]bool{}, undoes: map[int64][]int64{},
		took: map[int64]bool{}, back: map[int64]bool{},
	}
	if s.User == "" && s.Label == "" && s.Session == "" {
		selected.named = s.Seqs
	}
	first := map[string]int64{}
	var ids []string
	for _, c := range changes {
		selected.seqs[c.Seq] = true
		if seen, ok := first[c.Entry.ID]; !ok {
			ids = append(ids, c.Entry.ID)
			first[c.Entry.ID] = c.Seq
		} else {
			first[c.Entry.ID] = min(seen, c.Seq)
		}
	}
	if len(selected.seqs) > api.MaxUndoes {
		return goal{}, tooMany()
	}
	for seq := range selected.seqs {
		g.undoes = append(g.undoes, seq)
	}
	slices.Sort(g.undoes)

	histories := make([][]api.Change, len(ids))
	err = each(ctx, len(ids), func(ctx context.Context, i int) (err error) {
		histories[i], err = entryHistory(ctx, d, ids[i], first[ids[i]], true)
		return err
	})
	if err != nil {
		return goal{}, err
	}
	if err := selected.follow(ctx, histories, g.undoes); err != nil {
		return goal{}, err
	}
	targets := make([]*target, len(ids))
	err = each(ctx, len(ids), func(ctx context.Context, i int) (err error) {
		targets[i], err = without(ctx, d, histories[i], selected.seqs, first[ids[i]])
		if targets[i] != nil {
			targets[i].back = selected.broughtBack(histories[i], first[ids[i]])
		}
		if t := targets[i]; g.prefix != "" && t != nil && t.reason == "" && t.now.exists {
			if !t.want.exists && t.cameBack {
				t.leave("It came from the trash or from outside this folder, and that is not visible here.")
			} else if e, err := d.StatID(ctx, t.id); isGone(err) {
				t.missing = true
			} else if err != nil {
				return err
			} else if e.Rev != t.rev {
				t.leave(unseen)
			}
		}
		if s.Folder != "" && err == nil && targets[i] != nil {
			// A folder above it may have moved since it changed.
			if e, err := d.StatID(ctx, ids[i]); err == nil {
				targets[i].path = e.Path
			} else if !isGone(err) {
				return err
			}
		}
		if e := histories[i][0]; g.prefix != "" && targets[i] == nil && err == nil && e.Entry.Deleted && !selected.seqs[e.Seq] {
			// Someone deleted it, or moved it to a place that this caller cannot
			// see. outOfSight tells these, which have no rev, apart.
			targets[i] = &target{id: ids[i], kind: e.Entry.Kind, path: e.Entry.Path, want: state{exists: true}}
		}
		return err
	})
	if err != nil {
		return goal{}, err
	}
	if g.prefix != "" {
		if err := outOfSight(ctx, d, targets); err != nil {
			return goal{}, err
		}
	}
	g.stays = map[string]bool{}
	// Restoring a folder brings all of its children back, but only the
	// folder has a restore in its history. It may be above the --in scope.
	for _, t := range targets {
		if t != nil && t.kind == api.Folder && t.back > 0 {
			if g.restored == nil {
				g.restored = map[string]int64{}
			}
			g.restored[t.id] = t.back
		}
	}
	// What is in a folder that comes back into the named one belongs to it too.
	inside := []string{s.Folder}
	for i := 0; s.Folder != "" && i < len(inside); i++ {
		for _, t := range targets {
			if t != nil && t.kind == api.Folder && t.now.exists && t.want.exists && t.touched(inside[i]) && !slices.Contains(inside, t.path) {
				inside = append(inside, t.path)
			}
		}
	}
	for _, t := range targets {
		switch {
		case t == nil:
		case s.Folder == "" || slices.ContainsFunc(inside, func(folder string) bool { return names.Within(t.path, folder) || t.touched(folder) }):
			g.targets = append(g.targets, t)
		case t.kind == api.Folder && t.now.exists != t.want.exists && names.Within(s.Folder, t.path):
			g.targets = append(g.targets, t.leave("It holds more than "+s.Folder+". Undo it without naming a folder."))
		default:
			g.stays[t.id] = true
		}
	}
	if preview != nil {
		preview.targets = make(map[string]*target, len(g.targets))
		for _, t := range g.targets {
			preview.targets[t.id] = t
		}
		preview.Actors = make(map[int64]api.Actor, len(g.undoes))
		preview.Imported = make(map[int64]bool)
		for _, c := range changes {
			if s.Folder == "" || preview.targets[c.Entry.ID] != nil {
				preview.Actors[c.Seq] = c.Entry.Actor
				if c.Past != nil {
					preview.Imported[c.Seq] = true
				}
			}
		}
	}
	return g, nil
}

const (
	unseen  = "Part of its history is not visible here."
	outside = "It is not in this folder any more."
)

// outOfSight leaves what is neither in the folder that the caller sees nor in its trash.
func outOfSight(ctx context.Context, d api.Drive, targets []*target) error {
	gone := func(t *target) bool { return t != nil && t.reason == "" && !t.now.exists && t.want.exists }
	if !slices.ContainsFunc(targets, gone) {
		return nil
	}
	trash, err := all(ctx, d, api.ListOptions{Deleted: true})
	if err != nil {
		return err
	}
	in := map[string]bool{}
	for _, e := range trash {
		in[e.ID] = true
	}
	for i, t := range targets {
		switch {
		case !gone(t):
		case !in[t.id]:
			t.leave(outside)
		case t.rev == 0:
			targets[i] = nil // deleted, so there is nothing to take back
		}
	}
	return nil
}

// selected knows the commits to take back. Undoing some of them did nothing
// that would be there without them, and neither did undoing that undo, so such
// commits belong to them.
type selected struct {
	d      api.Drive
	seqs   map[int64]bool
	undoes map[int64][]int64
	named  []int64        // the commits that the caller gave by number
	took   map[int64]bool // undid this same selection before
	back   map[int64]bool // undid one of those, and nobody named it
}

func (s *selected) follow(ctx context.Context, histories [][]api.Change, own []int64) error {
	undos := map[int64]bool{}
	for _, changes := range histories {
		for _, c := range changes {
			// An undo can only name earlier commits. Ignore the extra
			// history on the last page before the selection starts.
			if c.Undo && c.Seq > own[0] {
				undos[c.Seq] = true
			}
		}
	}
	if len(undos) == 0 {
		return nil
	}
	// Fetch independent commits together, then follow the chain oldest first.
	seqs := slices.Sorted(maps.Keys(undos))
	refs := make([][]int64, len(seqs))
	err := each(ctx, len(seqs), func(ctx context.Context, i int) error {
		c, err := s.d.CommitAt(ctx, seqs[i])
		if err != nil && !isGone(err) {
			return err
		}
		refs[i] = c.Undoes
		return nil
	})
	if err != nil {
		return err
	}
	for i, seq := range seqs {
		undone := refs[i]
		// A restore can refer to an undo that also covered other files.
		s.undoes[seq] = undone
		if len(undone) == 0 || slices.ContainsFunc(undone, func(seq int64) bool { return !s.seqs[seq] }) {
			continue
		}
		s.seqs[seq] = true
		// A session can include its own undos, so compare with what was there before.
		before, _ := slices.BinarySearch(own, seq)
		if len(s.named) == 0 {
			// A writer can save again between selection and commit. An undo
			// of just the first part may be the one we are repeating.
			before = min(before, len(undone))
		}
		switch {
		case slices.Equal(undone, own[:before]):
			s.took[seq] = true
		case slices.ContainsFunc(undone, func(seq int64) bool { return s.took[seq] }):
			s.back[seq] = !slices.Contains(s.named, seq)
		case slices.ContainsFunc(undone, func(seq int64) bool { return s.back[seq] }):
			s.took[seq] = true
		}
	}
	return nil
}

// broughtBack returns the commit that took back an earlier undo of the same
// selection for this entry, or 0. A repeated request looks just like that undo.
func (s *selected) broughtBack(changes []api.Change, first int64) int64 {
	for i, c := range changes {
		switch {
		case s.back[c.Seq]:
			return c.Seq
		case s.took[c.Seq]:
			return 0
		case c.Kind != api.OpRestore || i+1 == len(changes) || slices.Contains(s.named, c.Seq):
			continue
		case c.Entry.Kind != api.Folder && !s.seqs[c.Seq]:
			// Only a folder's history records the return of all its children.
			continue
		}
		previous := changes[i+1].Seq
		// A save outside --in can age out of --since while this entry's
		// first selected save is still one the earlier undo took back.
		if s.took[previous] || len(s.named) == 0 && slices.Contains(s.undoes[previous], first) {
			return c.Seq
		}
	}
	return 0
}

// without replays the history of one entry, newest first, leaving the selected
// commits out. It returns nil if the entry is as it should be.
func without(ctx context.Context, d api.Drive, changes []api.Change, skip map[int64]bool, first int64) (*target, error) {
	var steps []api.Change // the last change of every commit
	for _, c := range slices.Backward(changes) {
		if n := len(steps); n > 0 && steps[n-1].Seq == c.Seq {
			c.PrevRev = steps[n-1].PrevRev
			steps[n-1] = c
		} else {
			steps = append(steps, c)
		}
	}
	start := slices.IndexFunc(steps, func(c api.Change) bool { return c.Seq == first })
	if start < 0 {
		return nil, nil
	}
	was := state{}
	for _, c := range steps[:start] {
		is := stateOf(c.Entry)
		// A commit can write a file and delete it. What it wrote is in the trash.
		if !is.exists && (is.content.cid == "" || is.content.cid == was.content.cid) {
			is.content = was.content
		}
		was = is
	}
	last := steps[len(steps)-1]
	t := &target{id: last.Entry.ID, kind: last.Entry.Kind, path: last.Entry.Path, rev: last.Entry.Rev, first: first, want: was, shared: last.SharedCreate}
	for _, c := range steps[start:] {
		t.paths = append(t.paths, c.Entry.Path, c.From)
	}
	for i, c := range steps[start:] {
		if i += start; i > 0 && c.PrevRev != steps[i-1].Entry.Rev || i == 0 && c.PrevRev != 0 {
			return t.leave(unseen), nil
		}
	}
	if start > 0 {
		t.others = steps[start-1].Seq
	}
	merged := false
	for _, c := range steps[start:] {
		is := stateOf(c.Entry)
		if !is.exists && (is.content.cid == "" || is.content.cid == was.content.cid) {
			is.content = was.content
		}
		before, spans := t.want.content, len(t.kept)
		if skip[c.Seq] {
			if !was.exists && is.exists {
				t.born, t.cameBack = c.Seq, c.PrevRev != 0 && !c.Undo
			}
		} else {
			t.others = c.Seq
			reason, joined, err := t.follow(ctx, d, was, is, c)
			if err != nil {
				return nil, err
			}
			if reason != "" {
				return t.leave(reason), nil
			}
			merged = merged || joined
			if err := t.moveKept(ctx, d, before, t.kept[:spans]); err != nil {
				return nil, err
			}
			if !was.same(is) {
				t.later = who(c.Entry.Actor)
			}
		}
		was = is
	}
	if t.now = was; t.want.same(t.now) && len(t.kept) == 0 {
		return nil, nil
	}
	t.merged = merged
	return t, nil
}

// follow applies a later change by someone else to what the entry would have been.
func (t *target) follow(ctx context.Context, d api.Drive, was, is state, c api.Change) (reason string, merged bool, err error) {
	by := who(c.Entry.Actor)
	if was.exists && !is.exists {
		t.want.exists = false
		return "", false, nil
	}
	if was.same(is) {
		return "", false, nil
	}
	if !t.want.exists {
		if was.exists || is.content.cid != was.content.cid {
			return by + " changed it later.", false, nil
		}
		return by + " brought it back later.", false, nil
	}
	if was.parent != is.parent || was.name != is.name || !was.exists {
		t.want.parent, t.want.name = is.parent, is.name
	}
	if was.exec != is.exec {
		t.want.exec = is.exec
	}
	switch {
	case was.content.cid == is.content.cid:
	case t.want.content.cid == was.content.cid:
		t.want.content = is.content
	case t.want.content.cid == is.content.cid:
	default:
		joined, kept, why, err := combine(ctx, d, t.id, is.name, was.content, t.want.content, is.content)
		if err != nil {
			return "", false, err
		}
		if why != "" {
			return by + why, false, nil
		}
		if len(kept) > 0 {
			t.kept, t.keptBy = append(t.kept, kept...), by
		}
		t.want.content = joined
		return "", true, nil
	}
	return "", false, nil
}

// combine merges two versions of a file if that is certain. Where both changed
// the same lines it may keep theirs there, and then says where.
func combine(ctx context.Context, d api.Drive, id, name string, base, ours, theirs content) (content, []merge.Span, string, error) {
	const same = " changed the same part later."
	var texts [3][]byte
	for i, c := range []content{base, ours, theirs} {
		if !merge.Can(name, c.size) {
			return content{}, nil, same, nil
		}
		var err error
		if texts[i], err = c.read(ctx, d, id); isGone(err) {
			return content{}, nil, same, nil
		} else if err != nil {
			return content{}, nil, "", err
		}
	}
	if merged, ok := merge.Merge(name, texts[0], texts[1], texts[2]); ok {
		return contentOf(merged), nil, "", nil
	}
	merged, kept, ok := merge.Partial(name, texts[0], texts[1], texts[2])
	// If nothing of the change can go, the whole file stays.
	switch {
	case ok && len(kept) > 0 && !bytes.Equal(merged, texts[2]):
		return contentOf(merged), kept, "", nil
	case merge.Touching(name, texts[0], texts[1], texts[2]):
		return content{}, nil, " made a neighboring edit that Undo cannot safely separate.", nil
	}
	return content{}, nil, same, nil
}

// moveKept moves the kept lines along when a later change moves them in want.
func (t *target) moveKept(ctx context.Context, d api.Drive, before content, spans []merge.Span) error {
	if len(spans) == 0 || before.cid == t.want.content.cid {
		return nil
	}
	old, err := before.read(ctx, d, t.id)
	if err != nil {
		return err
	}
	now, err := t.want.content.read(ctx, d, t.id)
	if err != nil {
		return err
	}
	edits := script(cutLines(old), cutLines(now))
	at := func(line int, end bool) int {
		shift := 0
		for _, e := range edits {
			switch {
			case line < e.lo || line == e.lo && !(end && e.lo == e.hi):
				return line + shift
			case line < e.hi && end:
				return e.to
			case line < e.hi:
				return e.from
			}
			shift = e.to - e.hi
		}
		return line + shift
	}
	for i := range spans {
		spans[i] = merge.Span{First: at(spans[i].First-1, false) + 1, Last: at(spans[i].Last, true)}
	}
	return nil
}

// keptLines names the lines that stay, such as "4" or "12-13, 40".
func (t *target) keptLines() string {
	spans := slices.SortedFunc(slices.Values(t.kept), func(a, b merge.Span) int { return a.First - b.First })
	var all []string
	for _, s := range slices.Compact(spans) {
		switch {
		case s.Last < s.First:
			all = append(all, fmt.Sprintf("after %d", s.First-1))
		case s.Last == s.First:
			all = append(all, fmt.Sprint(s.First))
		default:
			all = append(all, fmt.Sprintf("%d-%d", s.First, s.Last))
		}
	}
	return strings.Join(all, ", ")
}
