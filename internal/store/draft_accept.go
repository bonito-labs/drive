package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

func (a *Account) AcceptDraft(ctx context.Context, draft string, req api.AcceptRequest) (api.Acceptance, error) {
	var done api.Acceptance
	if req.Key == "" || len(req.Key) > 200 || len(req.Message) > 10000 {
		return done, api.Errorf(api.CodeInvalid, "Accepting needs a key of up to 200 bytes, and a message can be 10000 long.")
	}
	encoded, err := json.Marshal(struct {
		Draft string
		api.AcceptRequest
	}{draft, req})
	if err != nil {
		return done, api.Errorf(api.CodeInvalid, "That request cannot be read.")
	}
	hash := sha256.Sum256(encoded)
	// Most of the work happens before the transaction that has to see nobody else write.
	answered := false
	if err := a.drafting(ctx, draft, func(q *conn, c caller, _ driveRow, in access) error {
		f, err := q.fork(in.tree.drive)
		if err != nil {
			return err
		}
		done, answered, err = q.acceptedBefore(f.parent, c.token.ID, req.Key, hash[:])
		if err != nil || answered {
			return err
		}
		return mayAccept(c, in)
	}); api.CodeOf(err) == api.CodeNotFound && err != nil {
		if before, ok, again := a.acceptedThen(ctx, draft, req.Key, hash[:]); ok || again != nil {
			return before, again
		}
		return done, err
	} else if err != nil || answered {
		return done, err
	}
	if err := a.update(ctx, draft, 100, req.Opening); err != nil {
		return done, err
	}
	err = a.s.merging(ctx, func(t *txn, m merges) error {
		c, err := a.caller(t.conn)
		if err != nil {
			return err
		}
		d, in, err := t.drafted(c, draft)
		if err != nil {
			return err
		}
		if err := mayAccept(c, in); err != nil {
			return err
		}
		done, err = a.s.accept(t, c, d, in, req, hash[:], m)
		return err
	})
	return done, err
}

func (q *conn) acceptedBefore(drive int64, token, key string, hash []byte) (api.Acceptance, bool, error) {
	var done api.Acceptance
	var first, result []byte
	ok, err := q.get(`SELECT hash, result FROM keys WHERE drive = ? AND token = ? AND key = ?`, []any{drive, token, key}, &first, &result)
	if err != nil || !ok {
		return done, false, err
	}
	if string(first) != string(hash) {
		return done, true, api.Errorf(api.CodeKeyReused, "That key was already used for a different change.")
	}
	if result, err = lengthen(result); err != nil {
		return done, true, err
	}
	return done, true, json.Unmarshal(result, &done)
}

// acceptedThen answers a request again whose draft was dropped since.
func (a *Account) acceptedThen(ctx context.Context, draft, key string, hash []byte) (done api.Acceptance, ok bool, err error) {
	err = a.s.read(ctx, func(q *conn) error {
		c, err := a.caller(q)
		if err != nil {
			return err
		}
		var parent int64
		if drive, _, named := strings.Cut(draft, "/"); named {
			d, err := q.drive(c, drive)
			if err != nil {
				return err
			}
			parent = d.n
		} else if found, err := q.get(`SELECT f.parent FROM drafts f JOIN drives d ON d.n = f.n WHERE d.id = ? AND d.deleted IS NOT NULL`, []any{draft}, &parent); err != nil || !found {
			return err
		}
		done, ok, err = q.acceptedBefore(parent, c.token.ID, key, hash)
		return err
	})
	return done, ok, err
}

func mayAccept(c caller, in access) error {
	if err := c.person(); err != nil {
		return api.Errorf(api.CodeForbidden, "A person has to accept a draft, on a computer they signed in on: bonito draft accept, or bonito open to do it in a browser.")
	}
	if !in.write {
		return readOnly()
	}
	return nil
}

func (s *Store) checkDraftOpening(q *conn, d driveRow, expected string) error {
	if expected == "" {
		return nil
	}
	if _, opening, err := s.draftOpening(q, d); err != nil {
		return err
	} else if opening != expected {
		return api.Errorf(api.CodeStale, "This review is out of date. Look at the draft again before accepting it.")
	}
	return nil
}

// accept makes what differs in a draft one commit on its drive.
func (s *Store) accept(t *txn, who caller, d driveRow, in access, req api.AcceptRequest, hash []byte, m merges) (api.Acceptance, error) {
	done := api.Acceptance{Left: []api.DraftChange{}}
	f, err := t.fork(d.n)
	if err != nil {
		return done, err
	}
	if before, ok, err := t.acceptedBefore(f.parent, who.token.ID, req.Key, hash); err != nil || ok {
		return before, err
	}
	if held, err := t.heldAlready(f.parent, who.token.ID, req.Key, hash); err != nil {
		return done, err
	} else if held != nil {
		return done, held
	}
	if err := s.checkDraftOpening(t.conn, d, req.Opening); err != nil {
		return done, err
	}
	for left := int64(1); left > 0; {
		if left, err = s.updateDraft(t, in, m, 0); err != nil {
			return done, err
		}
		if _, in, err = t.drafted(who, d.id); err != nil {
			return done, err
		}
	}
	on, err := t.access(who, f.parent)
	if err != nil {
		return done, err
	}
	if err := cmp.Or(api.Ahead(req.Seq, in.seq), api.Ahead(req.Base, on.seq)); err != nil {
		return done, err
	}
	// Accepting everything includes changes that may have disappeared from
	// the review since. Only updates from the drive have no user.
	if len(req.Only) == 0 && in.seq > req.Seq {
		var one int
		if edited, err := t.get(`SELECT 1 FROM commits WHERE drive = ? AND seq > ? AND user <> '' ORDER BY seq LIMIT 1`, []any{d.n, req.Seq}, &one); err != nil {
			return done, err
		} else if edited {
			return done, api.Errorf(api.CodeStale, "The draft changed since you looked. Look at it again, then accept it.")
		}
	}
	all, err := t.changed(in)
	if err != nil {
		return done, err
	}
	p := &picking{t: t, in: in, on: on, only: map[string]bool{}, all: map[string]*difference{}, left: map[string]string{}}
	for _, id := range req.Only {
		p.only[id] = true
	}
	for i := range all {
		p.all[all[i].Entry.ID] = &all[i]
	}
	if err := p.pick(all, req); err != nil {
		return done, err
	}
	now := s.now().UTC()
	var c *commit
	for {
		if err := p.emptied(all); err != nil {
			return done, err
		}
		c = &commit{
			s: s, t: t, tree: t.tree(f.parent, forever), scope: on.scope, drive: f.parent, holder: who.token.ID, seq: on.seq + 1, now: now,
			small: map[string][]byte{}, lists: map[string][]string{},
		}
		nodes, err := p.nodes(all)
		if err != nil {
			return done, err
		}
		stuck, err := c.arrange(nodes)
		if err != nil {
			return done, err
		}
		if len(stuck) == 0 {
			if elsewhere, err := p.elsewhere(all, c); err != nil {
				return done, err
			} else if !elsewhere {
				break
			}
		}
		for _, n := range stuck {
			if err := p.leave(n, c); err != nil {
				return done, err
			}
		}
	}
	for _, diff := range all {
		id := diff.Entry.ID
		if why, ok := p.left[id]; ok && (len(p.only) == 0 || p.only[id]) {
			diff.Reason = why
			done.Left = append(done.Left, diff.DraftChange)
		} else if !ok {
			done.Accepted++
		}
	}
	if len(p.only) == 0 {
		if err := p.stayed(f, req, &done); err != nil {
			return done, err
		}
	}
	if done.Accepted > api.MaxDraftChanges {
		return done, api.Errorf(api.CodeInvalid, "This would change %d things at once, and at most %d are possible. Accept one folder at a time.", done.Accepted, api.MaxDraftChanges)
	}
	if len(c.log) > 0 {
		done.Seq = c.seq
		if err := s.commitDraft(t, c, d, who, p.taken(all), req.Message); err != nil {
			return done, err
		}
	}
	for i := range done.Left {
		if err := in.veilChange(&done.Left[i]); err != nil {
			return done, err
		}
	}
	result, err := json.Marshal(done)
	if err != nil {
		return done, err
	}
	return done, t.answer(f.parent, who.token.ID, req.Key, hash, result, false, s.keyTime())
}

// stayed adds what the draft deleted when it was looked at, and an update since
// brought back.
func (p *picking) stayed(f fork, req api.AcceptRequest, done *api.Acceptance) error {
	draft := p.in.tree.drive
	if p.in.seq <= req.Seq {
		return nil
	}
	ids, err := p.t.ids(`SELECT id FROM changes WHERE drive = ?1 AND seq > ?2 UNION SELECT id FROM drafted WHERE drive = ?1 ORDER BY id`, draft, req.Seq)
	if err != nil {
		return err
	}
	for _, id := range ids {
		d, ok, err := p.t.tree(draft, req.Seq).compare(p.t.tree(f.parent, req.Base), id)
		if err != nil {
			return err
		}
		if !ok || d.Kind != api.OpDelete {
			continue
		}
		if f.folder != "" {
			if in, err := p.t.tree(f.parent, req.Base).below(id, f.folder); err != nil {
				return err
			} else if !in {
				continue
			}
		}
		if _, there, err := p.in.tree.state(id); err != nil {
			return err
		} else if there {
			d.Reason = "The drive changed after you looked, and this is there again, so it was not deleted."
			done.Left = append(done.Left, d.DraftChange)
		}
	}
	return nil
}

// taken returns the changes that are accepted.
func (p *picking) taken(all []difference) []difference {
	return slices.DeleteFunc(slices.Clone(all), func(d difference) bool { _, left := p.left[d.Entry.ID]; return left })
}

// picking decides which changes of a draft one acceptance takes.
type picking struct {
	t    *txn
	in   access // the draft
	on   access // its drive
	only map[string]bool
	all  map[string]*difference
	left map[string]string // why a change stays in the draft
}

func (p *picking) pick(all []difference, req api.AcceptRequest) error {
	for id := range p.only {
		if p.all[id] == nil {
			return api.Errorf(api.CodeStale, "One of the changes you picked is no longer there. Look at the draft again.")
		}
	}
	// New folders above what was picked come along.
	for _, d := range all {
		if !p.only[d.Entry.ID] || d.Kind == api.OpDelete {
			continue
		}
		for id := d.is.Parent; id != api.RootID; {
			n, _, err := p.in.tree.node(id)
			if err != nil {
				return err
			}
			if above := p.all[id]; above != nil && above.Was == nil {
				p.only[id] = true
			}
			id = n.Parent
		}
	}
	var reviewed *tree
	var before, open map[string]conflict
	if p.in.seq > req.Seq {
		reviewed = p.t.tree(p.in.tree.drive, req.Seq)
		var err error
		if before, err = p.t.conflicts(reviewed); err != nil {
			return err
		}
		if open, err = p.t.conflicts(p.in.tree); err != nil {
			return err
		}
		if err := p.landed(reviewed, req.Base, before); err != nil {
			return err
		}
	}
	deletingFolder := false
	for _, d := range all {
		id := d.Entry.ID
		switch {
		case len(p.only) > 0 && !p.only[id]:
			p.left[id] = ""
			continue
		case d.Conflict != nil:
			p.left[id] = fmt.Sprintf("The drive changed this too: %s Put what should stay into it and delete %s.", d.Reason, d.Conflict.Path)
			continue
		}
		since := int64(0)
		if _, err := p.t.get(`SELECT seq FROM changes INDEXED BY changes_id WHERE drive = ? AND id = ? AND seq > ? LIMIT 1`, []any{p.in.tree.drive, id, req.Seq}, &since); err != nil {
			return err
		}
		if since == 0 {
			if _, err := p.t.get(`SELECT seq FROM changes INDEXED BY changes_id WHERE drive = ? AND id = ? AND seq > ? LIMIT 1`, []any{p.on.tree.drive, id, req.Base}, &since); err != nil {
				return err
			}
		}
		if since == 0 && reviewed != nil { // a folder above it may have moved or gone
			if seen, there, err := reviewed.path(id); err != nil {
				return err
			} else if there == d.is.Deleted || d.Kind != api.OpDelete && seen != d.Entry.Path {
				since = p.in.seq
			}
			_, was := before[id]
			if _, is := open[id]; was && !is && d.is.CID != d.was.CID { // settled by what happened to its copy
				since = p.in.seq
			}
		}
		if since != 0 {
			refusal := api.Errorf(api.CodeStale, "%s changed since you looked at the draft. Look at it again, then accept it.", d.Entry.Path)
			refusal.Current = &d.Entry
			return refusal
		}
		if d.Kind == api.OpDelete && d.Entry.Kind == api.Folder {
			deletingFolder = true
		}
	}
	if deletingFolder && reviewed != nil {
		return p.unseen(reviewed)
	}
	return nil
}

// landed adds the conflicts of deleted files that ended since the review
// because their copy was accepted alone, which removes their row.
func (p *picking) landed(reviewed *tree, base int64, before map[string]conflict) error {
	gone := map[string]bool{}
	for id, d := range p.all {
		if (len(p.only) == 0 || p.only[id]) && d.is.Deleted && d.is.CID != d.was.CID {
			gone[id] = true
		}
	}
	if len(gone) == 0 {
		return nil
	}
	copies := map[string]string{}
	if err := p.t.each(`SELECT id, copy_of FROM changes WHERE drive = ? AND seq > ? AND prev = 0 AND copy_of <> ''`, []any{p.on.tree.drive, base}, func(rows *sql.Rows) (bool, error) {
		var id, of string
		err := rows.Scan(&id, &of)
		if gone[of] {
			copies[id] = of
		}
		return true, err
	}); err != nil {
		return err
	}
	for id, of := range copies {
		if _, there, err := reviewed.path(id); err != nil {
			return err
		} else if !there {
			continue
		}
		if touched, err := p.t.touched(p.in.tree.drive, id, reviewed.seq); err != nil {
			return err
		} else if !touched {
			before[of] = conflict{}
		}
	}
	return nil
}

// unseen refuses to delete a folder with something that the draft still had
// elsewhere when it was looked at.
func (p *picking) unseen(reviewed *tree) error {
	ids, err := p.t.ids(`SELECT id FROM drafted WHERE drive = ? ORDER BY id`, p.in.tree.drive)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if p.all[id] != nil {
			continue
		}
		if _, there, err := p.in.tree.path(id); err != nil {
			return err
		} else if there {
			continue
		}
		if _, there, err := reviewed.path(id); err != nil {
			return err
		} else if !there {
			continue
		}
		now, there, err := p.on.tree.state(id)
		if err != nil {
			return err
		} else if !there {
			continue
		}
		for above := now.Parent; above != api.RootID; {
			if d := p.all[above]; d != nil && d.Kind == api.OpDelete {
				if _, left := p.left[above]; !left {
					refusal := api.Errorf(api.CodeStale, "%s would go with %s, and it was still in the draft when you looked. Look at it again, then accept it.", now.Path, d.Entry.Path)
					refusal.Current = &d.Entry
					return refusal
				}
			}
			n, _, err := p.on.tree.node(above)
			if err != nil {
				return err
			}
			above = n.Parent
		}
	}
	return nil
}

// emptied leaves the deleted folders out of which something that stays in the
// draft was moved, because on the drive it is still in them.
func (p *picking) emptied(all []difference) error {
	for _, d := range all {
		if _, left := p.left[d.Entry.ID]; !left || d.Was == nil || d.Kind == api.OpDelete {
			continue
		}
		for id := d.was.Parent; id != api.RootID; {
			if above := p.all[id]; above != nil && above.Kind == api.OpDelete {
				if _, left := p.left[id]; !left {
					p.left[id] = fmt.Sprintf("%s was moved out of it, and that is not accepted.", d.Was.Path)
				}
			}
			n, _, err := p.on.tree.node(id)
			if err != nil {
				return err
			}
			id = n.Parent
		}
	}
	return nil
}

// nodes returns what the accepted changes make of their entries. A folder that
// comes back on the drive brings what was in it there, so what the draft does
// not have, or is not accepted, goes away again.
func (p *picking) nodes(all []difference) ([]node, error) {
	var nodes []node
	accepted, cleared := map[string]bool{}, map[string]bool{}
	for _, d := range all {
		if _, left := p.left[d.Entry.ID]; !left {
			nodes, accepted[d.Entry.ID] = append(nodes, d.is), true
		}
	}
	var clear func(folder string) error
	clear = func(folder string) error {
		if cleared[folder] {
			return nil
		}
		cleared[folder] = true
		children, err := p.on.tree.all(folder)
		if err != nil {
			return err
		}
		for _, n := range children {
			if accepted[n.ID] {
				if n.Kind == api.Folder {
					err = clear(n.ID)
				}
			} else if _, left := p.left[n.ID]; !left || p.all[n.ID] != nil {
				n.Deleted = true
				nodes = append(nodes, n)
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	for _, d := range all {
		if accepted[d.Entry.ID] && d.Kind == api.OpRestore && d.is.Kind == api.Folder {
			if _, alive, err := p.on.tree.path(d.is.ID); err != nil {
				return nil, err
			} else if !alive {
				if err := clear(d.is.ID); err != nil {
					return nil, err
				}
			}
		}
	}
	return nodes, nil
}

// elsewhere leaves what would go to another path than the review shows, because
// a new name or place of a folder above it is not accepted.
func (p *picking) elsewhere(all []difference, c *commit) (bool, error) {
	// An edit picked without its folder move applies to the original file.
	// If the move was picked too, check the edit's final path even though
	// the file kept its name and parent ID. The move may have been blocked.
	moving := map[string]bool{}
	for _, d := range all {
		if d.Kind == api.OpMove && d.Entry.Kind == api.Folder && (len(p.only) == 0 || p.only[d.Entry.ID]) {
			moving[d.was.Path] = true
		}
	}
	movesWithFolder := func(path string) bool {
		for folder, _ := names.Split(path); folder != ""; folder, _ = names.Split(folder) {
			if moving[folder] {
				return true
			}
		}
		return false
	}
	found := false
	for _, d := range all {
		if _, left := p.left[d.Entry.ID]; left || d.Kind == api.OpDelete {
			continue
		}
		if d.was.ID != "" && !d.was.Deleted && d.is.samePlace(d.was) && !movesWithFolder(d.was.Path) {
			continue
		}
		if at, _, err := c.tree.path(d.Entry.ID); err != nil {
			return false, err
		} else if at != d.Entry.Path {
			p.left[d.Entry.ID], found = fmt.Sprintf("It would be at %s, because the change to a folder above it is not accepted.", at), true
		}
	}
	return found, nil
}

// leave keeps a change that cannot be placed in the draft, and says why.
func (p *picking) leave(n node, c *commit) error {
	if n.Deleted {
		p.left[n.ID] = "Something was moved out of it, and that is not accepted."
		return nil
	}
	reason := "The folder it belongs in is not on the drive."
	folder, _, err := p.in.tree.state(n.Parent)
	if err != nil {
		return err
	}
	if above := p.all[n.Parent]; above != nil {
		reason = fmt.Sprintf("It belongs in %s, which is not accepted.", folder.Path)
	}
	if other, taken, err := c.tree.child(n.Parent, n.Name); err != nil {
		return err
	} else if taken && other.ID != n.ID {
		reason = fmt.Sprintf("On the drive another file or folder is still at %s.", n.Path)
	}
	p.left[n.ID] = reason
	return nil
}

// commitDraft writes the commit and what the draft has to know about it.
func (s *Store) commitDraft(t *txn, c *commit, d driveRow, who caller, taken []difference, message string) error {
	if err := c.fits(true); err != nil {
		return err
	}
	writers, reads, err := t.work(d.n, taken)
	if err != nil {
		return err
	}
	c.actor = who.actor()
	c.accepted = &api.Accepted{By: c.actor, Draft: d.id, Name: d.name}
	if len(writers) > 1 {
		c.accepted.Writers = writers
	}
	if len(writers) > 0 && !slices.ContainsFunc(writers, func(w api.Actor) bool { w.Session = writers[0].Session; return w != writers[0] }) {
		if c.actor = writers[0]; len(writers) > 1 { // in several sessions
			c.actor.Session = ""
		}
	}
	for i := range c.log {
		c.log[i].n.Actor = c.actor
	}
	if reads, err = c.scope.visible(reads); err != nil {
		return err
	}
	if err := c.write(names.Text(message), reads[:min(len(reads), api.MaxReads)], nil); err != nil {
		return err
	}
	t.onCommit(func() { s.hub.moved(c.drive, c.seq) })
	if err := t.exec(`UPDATE drives SET bytes = (SELECT COALESCE(SUM(b.size), 0) FROM (SELECT DISTINCT block FROM uses WHERE drive = ?1) u JOIN blocks b ON b.n = u.block
		WHERE NOT EXISTS (SELECT 1 FROM uses p WHERE p.block = u.block AND p.drive = ?2)) WHERE n = ?1`, d.n, c.drive); err != nil {
		return err
	}
	if err := s.clearDraftAsk(t, d.n, true); err != nil {
		return err
	}
	if err := t.exec(`UPDATE drafts SET synced = ? WHERE n = ?`, c.seq, d.n); err != nil {
		return err
	}
	open, err := t.conflicts(t.tree(d.n, forever))
	if err != nil {
		return err
	}
	copies := map[string][]string{} // also of conflicts that are not open, because restoring their file would open them
	if err := t.each(`SELECT copy, id FROM conflicts WHERE drive = ?`, []any{d.n}, func(rows *sql.Rows) (bool, error) {
		var of, id string
		err := rows.Scan(&of, &id)
		copies[of] = append(copies[of], id)
		return true, err
	}); err != nil {
		return err
	}
	for _, diff := range taken {
		for _, id := range copies[diff.Entry.ID] { // the drive has the copy as a file now
			if err := t.exec(`DELETE FROM conflicts WHERE drive = ? AND id = ?`, d.n, id); err != nil {
				return err
			}
		}
		if _, copied := open[diff.Entry.ID]; copied {
			continue // the draft still has the copy, which is no work of its own
		}
		if err := t.exec(`DELETE FROM conflicts WHERE drive = ? AND id = ?`, d.n, diff.Entry.ID); err != nil {
			return err
		}
	}
	return t.tidy(d.n)
}

// tidy forgets what someone changed in a draft and is now as on the drive, so
// that it does not count as part of what is done to it later.
func (t *txn) tidy(draft int64) error {
	f, err := t.fork(draft)
	if err != nil {
		return err
	}
	var synced int64
	if _, err := t.get(`SELECT synced FROM drafts WHERE n = ?`, []any{draft}, &synced); err != nil {
		return err
	}
	ids, err := t.ids(`SELECT id FROM drafted WHERE drive = ?`, draft)
	if err != nil {
		return err
	}
	is, was := t.tree(draft, forever), t.tree(f.parent, synced)
	for _, id := range ids {
		if _, differs, err := is.compare(was, id); err != nil {
			return err
		} else if differs {
			continue
		}
		_, there, err := is.state(id)
		if err != nil {
			return err
		}
		if _, before, err := was.state(id); err != nil {
			return err
		} else if there != before { // it goes with its folder
			continue
		}
		if err := t.exec(`DELETE FROM drafted WHERE drive = ? AND id = ?`, draft, id); err != nil {
			return err
		}
	}
	return nil
}

// work finds who made some changes of a draft, and which versions on its drive
// they had read for it.
func (q *conn) work(draft int64, all []difference) ([]api.Actor, []api.Read, error) {
	commits := map[int64]bool{}
	for _, d := range all {
		if err := q.each(`SELECT seq FROM changes INDEXED BY changes_id WHERE drive = ? AND id = ? AND seq >= ?`, []any{draft, d.Entry.ID, d.since}, func(rows *sql.Rows) (bool, error) {
			var seq int64
			err := rows.Scan(&seq)
			commits[seq] = true
			return true, err
		}); err != nil {
			return nil, nil, err
		}
		if d.is.CID == "" {
			continue
		}
		// An update may have given what someone wrote a file of its own.
		var by, wrote int64
		if _, err := q.get(`SELECT COALESCE(MAX(k.user <> ''), 0) FROM changes c INDEXED BY changes_id JOIN commits k ON k.drive = c.drive AND k.seq = c.seq WHERE c.drive = ? AND c.id = ? AND c.seq >= ?`,
			[]any{draft, d.Entry.ID, d.since}, &by); err != nil {
			return nil, nil, err
		}
		if by == 0 {
			if ok, err := q.get(`SELECT c.seq FROM changes c JOIN commits k ON k.drive = c.drive AND k.seq = c.seq WHERE c.drive = ? AND c.cid = ? AND k.user <> '' ORDER BY c.seq DESC LIMIT 1`,
				[]any{draft, raw(d.is.CID)}, &wrote); err != nil {
				return nil, nil, err
			} else if ok {
				commits[wrote] = true
			}
		}
	}
	f, err := q.fork(draft)
	if err != nil {
		return nil, nil, err
	}
	var writers []api.Actor
	var reads []api.Read
	seqs := make([]int64, 0, len(commits))
	for seq := range commits {
		seqs = append(seqs, seq)
	}
	slices.Sort(seqs)
	for _, seq := range seqs {
		var by api.Actor
		var list []byte
		if _, err := q.get(`SELECT user, name, label, kind, session, reads FROM commits WHERE drive = ? AND seq = ?`, []any{draft, seq}, &by.User, &by.Name, &by.Label, &by.Kind, &by.Session, &list); err != nil {
			return nil, nil, err
		}
		if by.User == "" { // an update
			continue
		}
		if !slices.Contains(writers, by) {
			writers = append(writers, by)
		}
		var read []api.Read
		if list != nil {
			if err := json.Unmarshal(list, &read); err != nil {
				return nil, nil, err
			}
		}
		for _, r := range read {
			if r.Rev > f.seq { // the draft's own version, or one that an update brought in
				var ok bool
				if r.Rev, ok, err = q.sameOn(f.parent, draft, r); err != nil {
					return nil, nil, err
				} else if !ok {
					continue
				}
			}
			if !slices.Contains(reads, r) {
				reads = append(reads, r)
			}
		}
	}
	return writers, reads, nil
}

// sameOn finds the version on the drive that has the content of one in a draft.
func (q *conn) sameOn(drive, draft int64, r api.Read) (rev int64, ok bool, err error) {
	ok, err = q.get(`SELECT p.seq FROM changes d JOIN changes p INDEXED BY changes_id ON p.drive = ? AND p.id = d.id AND p.cid = d.cid AND p.until > p.seq
		WHERE d.drive = ? AND d.id = ? AND d.seq = ? AND d.until > d.seq ORDER BY p.seq DESC LIMIT 1`, []any{drive, draft, r.ID, r.Rev}, &rev)
	return rev, ok, err
}
