package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
	"github.com/bonito-labs/drive/internal/rules"
)

// guards reports whether the deletes of a commit are counted.
func guards(kind api.TokenKind, guard api.DeleteGuard) bool {
	return guard == api.GuardHold || kind != api.DeviceToken
}

// What one agent, with everything it made, can have waiting for a person.
var maxWaiting, maxWaitingBytes = 10_000, int64(32 << 20)

// settling is an approved hold while its commits are applied.
type settling struct {
	since int64 // seq of the drive before the first one
	rule  bool  // a rule of the drive held it
	seen  int64 // seq of the drive when the commit was set aside
	kept  map[string]bool
	mark  heldMark
	goes  []string        // paths of the files deleted so far
	made  map[string]bool // entries that are new
	log   []record        // what the last commit did
	gone  []node          // and the files it deleted

	folderSeen int64 // last commit safe to include in a recursive delete
	repeated   bool  // another key will receive this commit's answer
}

// root is the token whose deletes count together with those of this one: the
// first agent above it, so that an agent cannot start over by making a token.
func (q *conn) root(token string) (string, error) {
	for {
		var above string
		ok, err := q.get(`SELECT p.id FROM tokens t JOIN tokens p ON p.id = t.parent WHERE t.id = ? AND t.kind <> ? AND p.kind <> ?`,
			[]any{token, api.DeviceToken, api.DeviceToken}, &above)
		if err != nil || !ok {
			return token, err
		}
		token = above
	}
}

// keeper is the token that the holds of this one belong to: the first agent
// above it that sees the same of the drive. One that sees less has its own.
func (q *conn) keeper(token string, drive int64) (string, error) {
	for {
		var above string
		ok, err := q.get(`SELECT p.id FROM tokens t JOIN tokens p ON p.id = t.parent WHERE t.id = ?1 AND t.kind <> ?2 AND p.kind <> ?2
			AND COALESCE((SELECT folder FROM grants WHERE token = t.id AND drive = ?3), '') = COALESCE((SELECT folder FROM grants WHERE token = p.id AND drive = ?3), '')`,
			[]any{token, api.DeviceToken, drive}, &above)
		if err != nil || !ok {
			return token, err
		}
		token = above
	}
}

// less is where the deletes are counted that tokens made which see less of the
// drive than their root. A hold must not tell such a token how much its maker
// deleted, so that does not count against it, while its own count against the maker.
func less(root string) string { return root + "/less" }

// waiting returns the holds that tokens with this root asked for: those of
// deletes, and those of a rule.
func (q *conn) waiting(root string, drive int64) (deletes, asked []string, err error) {
	type open struct {
		id, token string
		reason    api.HoldReason
	}
	var all []open
	if err := q.each(`SELECT id, token, reason FROM holds WHERE drive = ?`, []any{drive}, func(rows *sql.Rows) (bool, error) {
		var o open
		err := rows.Scan(&o.id, &o.token, &o.reason)
		all = append(all, o)
		return true, err
	}); err != nil {
		return nil, nil, err
	}
	for _, o := range all {
		of, err := q.root(o.token)
		switch {
		case err != nil:
			return nil, nil, err
		case of != root:
		case o.reason == api.HeldDeletes:
			deletes = append(deletes, o.id)
		default:
			asked = append(asked, o.id)
		}
	}
	return deletes, asked, nil
}

func tooMuchWaits() error {
	return api.Errorf(api.CodeFull, "Too much is waiting for a person to decide. Ask them to approve or refuse it, then try again.")
}

// roomToWait refuses when tokens with this root have too much waiting already.
// That applies nothing, so it lets nothing past a hold.
func (q *conn) roomToWait(root string, drive int64, more int) error {
	deletes, asked, err := q.waiting(root, drive)
	if err != nil {
		return err
	}
	commits, size := 0, int64(more)
	for _, id := range append(deletes, asked...) {
		var n int
		var bytes int64
		if _, err := q.get(`SELECT COUNT(*), COALESCE(SUM(LENGTH(request)), 0) FROM held WHERE hold = ?`, []any{id}, &n, &bytes); err != nil {
			return err
		}
		commits, size = commits+n, size+bytes
	}
	if commits >= maxWaiting || size > maxWaitingBytes {
		return tooMuchWaits()
	}
	return nil
}

// contentWaits is the size of what a commit adds that is set aside. It takes
// room and counts as added, whether or not the drive has it already.
func (c *commit) contentWaits(req api.CommitRequest) (content int64, err error) {
	for _, op := range req.Ops {
		if op.Kind == api.OpPut && op.Content != nil {
			content += op.Content.Size
		}
	}
	if content == 0 {
		return 0, nil
	}
	if err := c.t.fits(c.drive, content, c.scope.folder == ""); err != nil {
		return 0, err
	}
	return content, c.spendInline()
}

// children calls fn with what is in a folder, as the running commit left it,
// until it says to stop.
func (c *commit) children(n node, fn func(child node) (bool, error)) (bool, error) {
	below := func(child node) (bool, error) {
		child.Path = strings.TrimPrefix(n.Path+"/"+child.Name, "/")
		return fn(child)
	}
	for last, limit := "", 1024; ; {
		batch, err := c.tree.children(n.ID, last, limit)
		if err != nil {
			return false, err
		}
		for _, child := range batch {
			last = child.Name
			if _, changed := c.tree.fresh[child.ID]; changed {
				continue
			}
			if more, err := below(child); err != nil || !more {
				return false, err
			}
		}
		if len(batch) < limit {
			break
		}
	}
	for _, child := range c.tree.fresh {
		if child.Parent == n.ID && !child.Deleted {
			if more, err := below(child); err != nil || !more {
				return false, err
			}
		}
	}
	return true, nil
}

// filesIn calls fn with every file at or below n, as the running commit left it.
func (c *commit) filesIn(n node, fn func(f node) bool) error {
	_, err := c.eachFile(n, fn)
	return err
}

func (c *commit) eachFile(n node, fn func(f node) bool) (bool, error) {
	if n.Kind == api.File {
		return fn(n), nil
	}
	return c.children(n, func(child node) (bool, error) { return c.eachFile(child, fn) })
}

// keepHeld leaves what an approved delete names as it is, since it changed.
func (c *commit) keepHeld(n node, why error) (api.OpResult, error) {
	if c.skipped == nil {
		c.skipped = why
	}
	err := c.filesIn(n, func(f node) bool { c.settling.kept[f.ID] = true; return true })
	return api.OpResult{Outcome: api.Unchanged, Entry: n.Entry}, err
}

// deleteUnchanged deletes what an approved delete of a folder still finds as it
// was, and keeps what changed since the rev base. What an earlier commit of the
// hold did to a file does not hide that someone else had changed it before.
func (c *commit) deleteUnchanged(n node, base int64) (api.OpResult, error) {
	base = min(base, c.settling.folderSeen)
	before := c.t.tree(c.drive, c.settling.since)
	changed := func(n node) (bool, error) {
		if n.Rev <= c.settling.since {
			return n.Rev > base, nil
		}
		was, _, err := before.stored(n.ID)
		return was.Rev > base, err
	}
	// A folder above that was moved or brought back means that all of it stays.
	for id := n.Parent; id != api.RootID; {
		above, ok, err := c.tree.node(id)
		moved := false
		if err == nil && ok {
			moved, err = changed(above)
		}
		if err != nil {
			return api.OpResult{}, err
		}
		if !ok || moved {
			return c.keepHeld(n, stale(n))
		}
		id = above.Parent
	}
	var sweep func(n node) (drop []node, kept bool, err error)
	sweep = func(n node) (drop []node, kept bool, err error) {
		if kept, err = changed(n); err != nil {
			return nil, true, err
		} else if kept {
			_, err = c.keepHeld(n, stale(n))
			return nil, true, err
		}
		if n.Kind == api.File {
			return []node{n}, false, nil
		}
		if _, err = c.children(n, func(child node) (bool, error) {
			below, held, err := sweep(child)
			drop, kept = append(drop, below...), kept || held
			return true, err
		}); err != nil || kept {
			return drop, kept, err
		}
		return []node{n}, false, nil
	}
	drop, kept, err := sweep(n)
	if err != nil {
		return api.OpResult{}, err
	}
	for _, d := range drop {
		if err := c.filesIn(d, func(f node) bool { c.gone = append(c.gone, f); return true }); err != nil {
			return api.OpResult{}, err
		}
		d.Deleted = true
		e, err := c.save(api.OpDelete, d, d.Path)
		if err != nil {
			return api.OpResult{}, err
		}
		if !kept {
			return api.OpResult{Outcome: api.Applied, Entry: e}, nil
		}
	}
	return api.OpResult{Outcome: api.Unchanged, Entry: n.Entry}, nil
}

func (q *conn) heldAlready(drive int64, token, key string, hash []byte) (*api.Error, error) {
	var id string
	var files int
	var first, rule, paths []byte
	ok, err := q.get(`SELECT h.id, h.files, h.rule, h.paths, d.hash FROM held d JOIN holds h ON h.id = d.hold WHERE d.drive = ? AND d.token = ? AND d.key = ?`,
		[]any{drive, token, key}, &id, &files, &rule, &paths, &first)
	if err != nil || !ok {
		return nil, err
	}
	if string(first) != string(hash) {
		return nil, api.Errorf(api.CodeKeyReused, "That commit key was already used for a different change.")
	}
	if rule == nil {
		return api.Held(id, files), nil
	}
	v := rules.Verdict{Files: files, Rule: &api.Rule{}}
	if err := errors.Join(json.Unmarshal(rule, v.Rule), json.Unmarshal(paths, &v.Paths)); err != nil {
		return nil, err
	}
	return v.Held(id), nil
}

// guard sets a commit aside when it takes back a shared create or deletes too
// much, alone or with what the same token deleted lately. Further counted
// deletes wait for a person while this hold is open.
func (c *commit) guard(req api.CommitRequest, hash []byte, shared bool) (*api.Error, error) {
	gone, err := c.counted()
	if err != nil {
		return nil, err
	} else if !shared && len(gone) == 0 {
		c.goAhead(0)
		return nil, nil
	}
	t, files := c.t, len(gone)
	root, err := t.root(c.holder)
	if err != nil {
		return nil, err
	}
	keeper, err := t.keeper(c.holder, c.drive)
	if err != nil {
		return nil, err
	}
	since := c.now.Add(-api.HoldWindow).UnixNano()
	pool := root
	if keeper != root {
		pool = less(root)
	}
	var recent int
	if _, err := t.get(`SELECT COALESCE(SUM(files), 0) FROM deletes WHERE token IN (?, ?) AND drive = ? AND time >= ?`, []any{pool, less(root), c.drive, since}, &recent); err != nil {
		return nil, err
	}
	var id string
	var held int
	var paths []string
	var list []byte
	open, err := t.get(`SELECT id, files, paths FROM holds WHERE drive = ? AND token = ? AND reason = 'deletes' AND closed = 0`, []any{c.drive, keeper}, &id, &held, &list)
	if err != nil {
		return nil, err
	}
	waiting, _, err := t.waiting(root, c.drive)
	if err != nil {
		return nil, err
	}
	if !shared && len(waiting) == 0 {
		deleted := recent + files
		total := deleted
		// Only what the token sees counts, or it could find out how many files there are.
		all := node{Entry: api.Entry{ID: api.RootID, Kind: api.Folder}}
		if c.scope.folder != "" {
			all.ID, all.Path = c.scope.folder, c.scope.path
		}
		if err := c.filesIn(all, func(node) bool {
			total++
			return total <= 4*deleted
		}); err != nil {
			return nil, err
		}
		if !api.ManyDeletes(deleted, total) {
			if err := t.exec(`DELETE FROM deletes WHERE token = ? AND drive = ? AND time < ?`, pool, c.drive, since); err != nil {
				return nil, err
			}
			c.goAhead(files)
			return nil, t.exec(`INSERT INTO deletes (token, drive, time, files) VALUES (?, ?, ?, ?)`, pool, c.drive, c.now.UnixNano(), files)
		}
	} else if open {
		if err := json.Unmarshal(list, &paths); err != nil {
			return nil, err
		}
	}
	encoded, err := json.Marshal(req.Ops)
	if err != nil {
		return nil, err
	}
	ops, same := sha256.Sum256(encoded), int64(0)
	if len(waiting) > 0 {
		// Someone who asks for the same again is not deleting more.
		if _, err := t.get(`SELECT h.id, h.files, d.n FROM holds h JOIN held d ON d.hold = h.id
			WHERE h.drive = ? AND h.token = ? AND h.reason = 'deletes' AND d.ops = ? AND d.same = 0`, []any{c.drive, keeper, ops[:]}, &id, &held, &same); err != nil {
			return nil, err
		}
	}
	request := []byte{} // a repeat is answered as the first one, so only that keeps what was asked
	if same == 0 {
		if request, err = json.Marshal(askedRequest{req, c.seq - 1}); err != nil {
			return nil, err
		}
	}
	if err := t.roomToWait(root, c.drive, len(request)); err != nil {
		return nil, err
	}
	if same != 0 {
		return api.Held(id, held), t.hold(id, c, req.Key, hash, request, ops[:], same)
	}
	content, err := c.contentWaits(req)
	if err != nil {
		return nil, err
	}
	if !open {
		id = newID("hold")
	}
	for _, f := range c.gone { // also what alone would not have waited, since a yes deletes it too
		n, err := t.run(`INSERT INTO held_files (hold, id, drive) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, id, f.ID, c.drive)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			continue
		}
		held++
		if len(paths) < api.HoldPaths {
			paths = append(paths, f.Path)
		}
	}
	if list, err = json.Marshal(paths); err != nil {
		return nil, err
	}
	actor, err := json.Marshal(c.actor)
	if err != nil {
		return nil, err
	}
	if open {
		err = t.exec(`UPDATE holds SET files = ?, paths = ?, commits = commits + 1, bytes = bytes + ? WHERE id = ?`, held, list, content, id)
	} else {
		err = t.exec(`INSERT INTO holds (id, drive, token, actor, message, files, paths, commits, created, bytes) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?)`,
			id, c.drive, keeper, actor, names.Text(req.Message), held, list, c.now.UnixNano(), content)
	}
	if err != nil {
		return nil, err
	}
	t.onCommit(func() { c.s.hub.held(c.drive) })
	return api.Held(id, held), t.hold(id, c, req.Key, hash, request, ops[:], 0)
}

// hold keeps a commit until a person decides. same is the earlier one that it repeats, or 0.
func (t *txn) hold(id string, c *commit, key string, hash, request, ops []byte, same int64) error {
	actor, err := json.Marshal(c.actor)
	if err != nil {
		return err
	}
	return t.exec(`INSERT INTO held (hold, n, drive, token, key, hash, actor, request, ops, same)
		SELECT ?, COALESCE(MAX(n), 0) + 1, ?, ?, ?, ?, ?, ?, ?, ? FROM held WHERE hold = ?`, id, c.drive, c.holder, key, hash, actor, request, ops, same, id)
}

// decides reports whether the caller is a person who sees the whole drive.
func (a access) decides() bool { return a.actor.Kind == api.DeviceToken && a.scope.folder == "" }

func (d *Drive) Holds(ctx context.Context) ([]api.Hold, error) {
	holds := []api.Hold{}
	err := d.view(ctx, func(a access) error {
		mine, err := a.tree.q.keeper(a.holder, d.n)
		if err != nil {
			return err
		}
		return a.tree.q.each(`SELECT token, `+holdColumns+` FROM holds WHERE drive = ? ORDER BY created, id`, []any{d.n},
			func(rows *sql.Rows) (bool, error) {
				var token string
				h, err := readHold(func(to ...any) error { return rows.Scan(append([]any{&token}, to...)...) })
				if err == nil && (a.decides() || token == mine) {
					holds = append(holds, h)
				}
				return true, err
			})
	})
	return holds, err
}

const holdColumns = `id, actor, message, files, paths, commits, created, reason, rule`

func readHold(scan func(to ...any) error) (h api.Hold, err error) {
	var actor, paths, rule []byte
	var created int64
	if err := scan(&h.ID, &actor, &h.Message, &h.Files, &paths, &h.Commits, &created, &h.Reason, &rule); err != nil {
		return h, err
	}
	h.Created = time.Unix(0, created).UTC()
	err = errors.Join(json.Unmarshal(actor, &h.Actor), json.Unmarshal(paths, &h.Paths))
	if rule != nil {
		err = errors.Join(err, json.Unmarshal(rule, &h.Rule))
	}
	return h, err
}

// mergingHeld runs fn in a write transaction, again whenever it needed content merged.
func (d *Drive) mergingHeld(ctx context.Context, fn func(t *txn, merges map[mergeKey]merged) error) error {
	merges := map[mergeKey]merged{}
	for range 20 {
		err := d.s.write(ctx, func(t *txn) error { return fn(t, merges) })
		var need *needMerge
		if !errors.As(err, &need) {
			return err
		}
		if merges[need.key], err = d.s.merge(ctx, need); err != nil {
			return d.s.fault(err)
		}
	}
	return api.Errorf(api.CodeUnavailable, "The files in this change keep changing. Try again in a moment.")
}

// attempt runs fn, and takes back all it did when it fails.
func (t *txn) attempt(fn func() error) error {
	if err := t.exec("SAVEPOINT attempt"); err != nil {
		return err
	}
	after := len(t.after)
	failed := fn()
	if failed != nil {
		t.after = t.after[:after]
		clear(t.forks)
		if err := t.exec("ROLLBACK TO attempt"); err != nil {
			return err
		}
	}
	if err := t.exec("RELEASE attempt"); err != nil {
		return err
	}
	return failed
}

// withdraw checks the claimant and all aliases in the same write as removal.
// A second key can share a decision without changing the visible commit count.
func (d *Drive) withdraw(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	w := req.WithdrawIf
	var result api.CommitResult
	var reply error
	err := d.s.write(ctx, func(t *txn) error {
		a, err := d.access(t.conn)
		if err != nil {
			return err
		}
		if !a.write {
			return readOnly()
		}
		if w.Epoch != d.s.epoch {
			return api.Errorf(api.CodeStale, "The drive was restored. Check the pending save again.")
		}
		var answered bool
		result, answered, err = t.answered(d.n, a.holder, req.Key, req.AnswerFor)
		if err != nil || answered {
			reply = nil
			return err
		}
		held, err := t.heldAlready(d.n, a.holder, req.Key, req.AnswerFor)
		if err != nil {
			return err
		}
		if held == nil {
			return api.Errorf(api.CodeNotFound, "There is no recorded answer for that change.")
		}
		if held.Hold != w.Hold {
			return held
		}
		var data []byte
		ok, err := t.get(`SELECT d.request FROM held d JOIN holds h ON h.id = d.hold
			WHERE d.hold = ? AND h.reason = ? AND d.same = 0 AND NOT EXISTS
			(SELECT 1 FROM held x WHERE x.hold = d.hold AND x.n <> d.n)`, []any{w.Hold, api.HeldByRule}, &data)
		if err != nil {
			return err
		}
		if !ok {
			return held
		}
		var first askedRequest
		if err := json.Unmarshal(data, &first); err != nil {
			return err
		}
		if !w.Covers(first.Ops) {
			return held
		}
		reply = api.Withdrawn(w.Hold)
		done, err := json.Marshal(reply)
		if err != nil {
			return err
		}
		if err := d.removeHold(t, w.Hold); err != nil {
			return err
		}
		return t.answer(d.n, a.holder, req.Key, req.AnswerFor, done, true, d.s.keyTime())
	})
	if err != nil {
		return api.CommitResult{}, err
	}
	return result, reply
}

func (d *Drive) removeHold(t *txn, id string) error {
	t.onCommit(func() { d.s.hub.held(d.n) })
	for _, text := range []string{`DELETE FROM held WHERE hold = ?1`, `DELETE FROM holds WHERE id = ?1`,
		`DELETE FROM held_files WHERE hold = ?1`} {
		if err := t.exec(text, id); err != nil {
			return err
		}
	}
	return nil
}

func (d *Drive) SettleHold(ctx context.Context, id string, approve bool, mark string) (api.HoldResult, error) {
	var result api.HoldResult
	var other error
	err := d.mergingHeld(ctx, func(t *txn, merges map[mergeKey]merged) error {
		other = nil
		by, err := d.access(t.conn)
		if err != nil {
			return err
		}
		var token string
		var reason api.HoldReason
		ok, err := t.get(`SELECT token, reason FROM holds WHERE id = ? AND drive = ?`, []any{id, d.n}, &token, &reason)
		if err != nil {
			return err
		}
		if !by.decides() || !by.write {
			// Taking back many deletes would also take back that they were counted.
			mine, err := t.keeper(by.holder, d.n)
			if err != nil {
				return err
			}
			// The sender can take back one request. A single decision can
			// cover other requests too, even if only one edit is shown.
			var shared bool
			if _, err := t.get(`SELECT EXISTS(SELECT 1 FROM held WHERE hold = ? AND n > 1)`, []any{id}, &shared); err != nil {
				return err
			}
			if approve || !ok || reason != api.HeldByRule || token != mine || shared {
				return api.Errorf(api.CodeForbidden, "Only a person who may change this drive can decide this.")
			}
		}
		if !ok {
			return api.Errorf(api.CodeNotFound, "Nothing with that id is waiting. Someone may have decided it already.")
		}
		if approve && mark == "" {
			return api.SettledMark(mark, "none")
		}
		err = t.attempt(func() error {
			var work *settling
			var err error
			result, work, err = d.carryOut(t, by, id, approve, merges, nil)
			if err == nil && approve {
				other = api.SettledMark(mark, work.mark.String())
			}
			return cmp.Or(err, other)
		})
		if other != nil {
			// What the agent still adds waits apart, or a person could never answer in time.
			result = api.HoldResult{}
			return t.exec(`UPDATE holds SET closed = 1 WHERE id = ?`, id)
		}
		return err
	})
	return result, cmp.Or(err, other)
}

// Old requests have no recorded sequence. An individual file's exact
// revision can share a timestamp with the hold. A folder does not name its
// children, so a tied revision could be a later addition.
type holdRevisions struct {
	seen, before int64
}

// carryOut applies or refuses what waits, and says what that did.
func (d *Drive) carryOut(t *txn, by access, id string, approve bool, merges map[mergeKey]merged, preview *api.HeldDetail) (result api.HoldResult, work *settling, err error) {
	var token string
	var reason api.HoldReason
	var created int64
	if _, err := t.get(`SELECT token, reason, created FROM holds WHERE id = ?`, []any{id}, &token, &reason, &created); err != nil {
		return result, nil, err
	}
	type waiting struct {
		n, same                    int64
		token, key                 string
		hash, actor, request, done []byte
		refused, repeated          bool
	}
	var commits []waiting
	if err := t.each(`SELECT n, same, token, key, hash, actor, request FROM held WHERE hold = ? ORDER BY n`, []any{id}, func(rows *sql.Rows) (bool, error) {
		var w waiting
		err := rows.Scan(&w.n, &w.same, &w.token, &w.key, &w.hash, &w.actor, &w.request)
		commits = append(commits, w)
		return true, err
	}); err != nil {
		return result, nil, err
	}
	work = &settling{since: by.seq, rule: reason == api.HeldByRule, kept: map[string]bool{}, made: map[string]bool{}, mark: heldMark{sha256.New()}}
	var legacy holdRevisions
	var lastTime int64
	if _, err := t.get(`SELECT seq, time FROM commits WHERE drive = ? AND time <= ? ORDER BY seq DESC LIMIT 1`, []any{d.n, created}, &legacy.seen, &lastTime); err != nil {
		return result, nil, err
	}
	if lastTime == created {
		if _, err := t.get(`SELECT seq FROM commits WHERE drive = ? AND time < ? ORDER BY seq DESC LIMIT 1`, []any{d.n, created}, &legacy.before); err != nil {
			return result, nil, err
		}
	} else {
		legacy.before = legacy.seen
	}
	if err := d.removeHold(t, id); err != nil {
		return result, nil, err
	}
	root, err := t.root(token)
	if err != nil {
		return result, nil, err
	}
	keeper, err := t.keeper(token, d.n)
	if err != nil {
		return result, nil, err
	}
	pool := root
	if keeper != root {
		pool = less(root)
	}
	if reason == api.HeldDeletes && approve {
		if err := t.exec(`DELETE FROM deletes WHERE token IN (?, ?) AND drive = ?`, pool, less(root), d.n); err != nil {
			return result, nil, err
		}
	}
	// A single decision can answer several requests for the same change.
	// Mark the first one before applying it, while we know all its repeats.
	byNumber := map[int64]*waiting{}
	for i := range commits {
		w := &commits[i]
		byNumber[w.n] = w
		if first := byNumber[w.same]; first != nil {
			first.repeated = true
		}
	}
	for i := range commits {
		w := &commits[i]
		if first := byNumber[w.same]; first != nil {
			if err := t.answer(d.n, w.token, w.key, w.hash, first.done, first.refused, d.s.keyTime()); err != nil {
				return result, nil, err
			}
			continue
		}
		refusal := api.Refused(reason, by.actor.Name)
		if approve {
			var show *api.HeldCommit
			if preview != nil {
				show = &preview.Commits[result.Applied+result.Stale]
			}
			work.repeated = w.repeated
			done, err := d.applyHeld(t, w.token, w.actor, w.request, w.hash, merges, work, legacy, show)
			if err == nil {
				result.Applied++
				work.did(w.n, w.token, w.hash, preview)
				if w.done, err = json.Marshal(done); err != nil {
					return result, nil, err
				}
				continue
			}
			if !errors.As(err, &refusal) {
				return result, nil, err
			}
			if show != nil {
				show.Stale = true
			}
			result.Stale++
			work.mark.add("refused %d %s %x", w.n, w.token, w.hash)
		}
		w.refused = true
		if w.done, err = json.Marshal(refusal); err != nil {
			return result, nil, err
		}
		if err := t.answer(d.n, w.token, w.key, w.hash, w.done, true, d.s.keyTime()); err != nil {
			return result, nil, err
		}
	}
	slices.Sort(work.goes)
	result.Files, result.Kept = len(work.goes), len(work.kept)
	return result, work, nil
}

// heldMark stands for what the commits of a hold are and what they do to the drive.
type heldMark struct{ sum hash.Hash }

func (m heldMark) add(format string, values ...any) { fmt.Fprintf(m.sum, format+"\n", values...) }

func (m heldMark) String() string { return hex.EncodeToString(m.sum.Sum(nil)) }

// did adds what the last commit did, but not what is another each time that the
// same is done: revs, times and the ids of new entries.
func (s *settling) did(n int64, token string, hash []byte, preview *api.HeldDetail) {
	s.mark.add("applied %d %s %x", n, token, hash)
	var lines []string
	add := func(what string, n node, was string) {
		id := n.ID
		if s.made[id] {
			id = "new"
		}
		lines = append(lines, fmt.Sprintf("%s %s %q %q %s %t", what, id, n.Path, was, n.CID, n.Exec))
	}
	for _, r := range s.log {
		if r.prev == 0 {
			s.made[r.n.ID] = true
		}
		if preview != nil && r.op == api.OpDelete && r.n.Kind == api.Folder {
			preview.AddDeletedFolder(r.was)
		}
		add(string(r.op), r.n, r.was)
	}
	for _, f := range s.gone {
		add("gone", f, "")
		s.goes = append(s.goes, f.Path)
	}
	slices.Sort(lines)
	for _, line := range lines {
		s.mark.add("%s", line)
	}
}

// applyHeld applies a held commit with what its token may do now. After a refusal nothing has changed.
func (d *Drive) applyHeld(t *txn, token string, actor, request, hash []byte, merges map[mergeKey]merged, work *settling, legacy holdRevisions, show *api.HeldCommit) (result api.CommitResult, err error) {
	a, err := d.heldAccess(t.conn, token)
	if err != nil {
		return result, err
	}
	var req askedRequest
	if err := errors.Join(json.Unmarshal(actor, &a.actor), json.Unmarshal(request, &req)); err != nil {
		return result, err
	}
	work.seen = cmp.Or(req.Seen, legacy.seen)
	work.folderSeen = cmp.Or(req.Seen, legacy.before)
	err = t.attempt(func() (err error) {
		result, _, err = d.s.commit(t, a, req.CommitRequest, hash, merges, false, work)
		return err
	})
	if err == nil && show != nil {
		show.Preview(req.Ops, result)
	}
	return result, err
}

// heldAccess is what a token may do in the drive now, also after it ran out: a
// person can take longer to decide than the token lasted.
func (d *Drive) heldAccess(q *conn, token string) (access, error) {
	c := caller{token: api.TokenInfo{ID: token}}
	if ok, err := q.get(`SELECT user, scoped FROM tokens WHERE id = ?`, []any{token}, &c.user.ID, &c.scoped); err != nil {
		return access{}, err
	} else if !ok {
		return access{}, signedOut()
	}
	if c.scoped {
		var err error
		if c.grants, err = q.grants(token); err != nil {
			return access{}, err
		}
	}
	return q.access(c, d.n)
}
