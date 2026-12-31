package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
	"github.com/bonito-labs/drive/internal/rules"
)

// maxAsked is how many changes of one agent, with everything it made, can wait
// because of a rule.
var maxAsked = 20

// savedRules is how a drive keeps its rules.
type savedRules struct {
	Rev   int64      `json:"rev"`
	Rules []api.Rule `json:"rules"`
}

func (q *conn) rulesOf(drive int64) (saved savedRules, err error) {
	var data []byte
	if _, err := q.get(`SELECT rules FROM drives WHERE n = ? AND rules IS NOT NULL`, []any{drive}, &data); err != nil || data == nil {
		return saved, err
	}
	return saved, json.Unmarshal(data, &saved)
}

// shared reports whether more than one person can open a drive, or will with an
// invitation that is still good.
func (q *conn) shared(drive int64, now time.Time) (bool, error) {
	var people int
	_, err := q.get(`SELECT (SELECT COUNT(*) FROM members WHERE drive = ?1) + (SELECT COUNT(*) FROM invites WHERE drive = ?1 AND user = '' AND expires > ?2)`,
		[]any{drive, now.UnixNano()}, &people)
	return people > 1, err
}

func (d *Drive) Rules(ctx context.Context) (api.Rules, error) {
	var list api.Rules
	err := d.view(ctx, func(a access) error {
		drive, err := a.tree.main()
		if err != nil {
			return err
		}
		saved, err := a.tree.q.rulesOf(drive)
		if err != nil {
			return err
		}
		shared, err := a.tree.q.shared(drive, d.s.now())
		list = api.Rules{Rev: saved.Rev, Rules: rules.Within(saved.Rules, a.path), Always: rules.Always(shared), Shared: shared}
		return err
	})
	return list, err
}

func (d *Drive) SetRules(ctx context.Context, list api.Rules) (api.Rules, error) {
	checked := slices.Clone(list.Rules)
	for i := range checked {
		if err := rules.Check(&checked[i]); err != nil {
			return api.Rules{}, err
		}
	}
	if _, err := rules.Compile(checked, false); err != nil {
		return api.Rules{}, err
	}
	saved := savedRules{Rev: list.Rev + 1, Rules: checked}
	if saved.Rules == nil {
		saved.Rules = []api.Rule{}
	}
	var shared bool
	err := d.s.write(ctx, func(t *txn) error {
		a, err := d.access(t.conn)
		if err != nil {
			return err
		}
		if !a.decides() || !a.write || a.role != api.Owner || d.n < 0 {
			return api.Errorf(api.CodeForbidden, "Only an owner of this drive can change its rules, on a computer they signed in on.")
		}
		now, err := t.rulesOf(d.n)
		if err != nil {
			return err
		}
		if now.Rev != list.Rev {
			return api.Errorf(api.CodeStale, "The rules changed since you read them. Read them again, then redo your change.")
		}
		if shared, err = t.shared(d.n, d.s.now()); err != nil {
			return err
		}
		data, err := json.Marshal(saved)
		if err != nil {
			return err
		}
		return t.exec(`UPDATE drives SET rules = ? WHERE n = ?`, data, d.n)
	})
	return api.Rules{Rev: saved.Rev, Rules: saved.Rules, Always: rules.Always(shared), Shared: shared}, err
}

// main is the drive that this tree is of, also when it is that of a draft.
func (t *tree) main() (int64, error) {
	if t.drive >= 0 {
		return t.drive, nil
	}
	f, err := t.q.fork(t.drive)
	return f.parent, err
}

// before is where an entry was before the running commit, and whether it was there.
func (t *tree) before(id string) (string, bool, error) {
	var parts []string
	for id != api.RootID {
		n, ok, err := t.stored(id)
		if err != nil || !ok || n.Deleted {
			return "", false, err
		}
		parts = append(parts, n.Name)
		id = n.Parent
	}
	slices.Reverse(parts)
	return strings.Join(parts, "/"), true, nil
}

// judge says what the rules of the drive make of the running commit. It looks at
// what the commit comes to for each file and folder, not at the way there.
func (c *commit) judge() (*rules.Verdict, error) {
	v := &rules.Verdict{}
	if c.settling != nil || c.accepted != nil || c.updating {
		return v, nil // a person decided it already
	}
	drive, err := c.tree.main()
	if err != nil {
		return v, err
	}
	saved, err := c.t.rulesOf(drive)
	if err != nil {
		return v, err
	}
	shared, err := c.t.shared(drive, c.now)
	if err != nil {
		return v, err
	}
	set, err := rules.Compile(saved.Rules, shared)
	if err != nil || !set.Concerns(c.actor.Kind) {
		return v, err
	}
	decide := func(n node, act api.Act, path string, appends func() (bool, error)) error {
		r, err := set.Decide(c.actor.Kind, act, path, appends)
		// What a draft holds waits for a person anyway.
		if err != nil || r == nil || c.drive < 0 && r.Effect != api.RuleRefuse {
			return err
		}
		if c.scope.folder != "" && r.Where != nil {
			// The places of a rule may be ones that the caller cannot see.
			here := *r
			here.Where, r = nil, &here
		}
		file := ""
		if n.Kind == api.File {
			file = n.ID
		}
		v.Add(r, act, path, file)
		return nil
	}
	type place struct {
		path  string
		there bool
	}
	var weigh func(n node, was, is place) error
	weigh = func(n node, was, is place) error {
		if was == is {
			if !is.there || n.Kind != api.File {
				return nil
			}
			old, _, err := c.tree.stored(n.ID)
			if err != nil || old.CID == n.CID && old.Exec == n.Exec {
				return err
			}
			return decide(n, api.ActEdit, is.path, func() (bool, error) { return c.extends(old, n) })
		}
		if was.there {
			if err := decide(n, api.ActDelete, was.path, nil); err != nil {
				return err
			}
		}
		if is.there {
			if err := decide(n, api.ActCreate, is.path, nil); err != nil {
				return err
			}
		}
		if n.Kind != api.Folder {
			return nil
		}
		_, err := c.children(n, func(child node) (bool, error) {
			if _, own := c.tree.fresh[child.ID]; own {
				return true, nil // it is in the log itself
			}
			below := func(p place) place { return place{strings.TrimPrefix(p.path+"/"+child.Name, "/"), p.there} }
			return true, weigh(child, below(was), below(is))
		})
		return err
	}
	seen := map[string]bool{}
	for _, r := range c.log {
		if seen[r.n.ID] {
			continue
		}
		seen[r.n.ID] = true
		var was, is place
		if was.path, was.there, err = c.tree.before(r.n.ID); err != nil {
			return v, err
		}
		if is.path, is.there, err = c.tree.path(r.n.ID); err != nil {
			return v, err
		}
		if !is.there {
			is.path = was.path
		}
		n := c.tree.fresh[r.n.ID]
		if err := weigh(n, was, is); err != nil {
			return v, err
		}
	}
	return v, nil
}

// extends reports whether a file only had something added to its end.
func (c *commit) extends(old, n node) (bool, error) {
	if old.Exec != n.Exec || n.Size < old.Size {
		return false, nil
	}
	if old.Size == 0 {
		return true, nil
	}
	was, err := c.blocksOf(old)
	if err != nil {
		return false, err
	}
	is, err := c.blocksOf(n)
	if err != nil {
		return false, err
	}
	last := len(was) - 1
	if len(is) <= last || !slices.Equal(was[:last], is[:last]) {
		return false, nil
	}
	if was[last] == is[last] {
		return true, nil
	}
	if old.Size%api.BlockSize == 0 {
		return false, nil
	}
	for _, hash := range []string{was[last], is[last]} {
		if _, ok := c.small[hash]; !ok {
			if err := c.s.near(c.t.conn, hash); err != nil {
				return false, err
			}
		}
	}
	ctx, cancel := context.WithTimeout(bg, 20*time.Second)
	defer cancel()
	load := func(hash string) ([]byte, error) {
		if data, ok := c.small[hash]; ok {
			return data, nil
		}
		return c.s.block(ctx, c.t.conn, hash)
	}
	a, err := load(was[last])
	if err != nil {
		return false, err
	}
	b, err := load(is[last])
	return bytes.HasPrefix(b, a), err
}

// askedRequest is a commit that was set aside.
type askedRequest struct {
	api.CommitRequest
	Seen int64 `json:"seen,omitempty"` // seq of the drive then
}

// movesWhatWasSeen refuses an approved commit that takes to another place what
// changed since it was set aside. Such a change needs no approval in the old
// place, and the person who approved was not shown it.
func (c *commit) movesWhatWasSeen() error {
	seen := map[string]bool{}
	for _, r := range c.log {
		id := r.n.ID
		if seen[id] {
			continue
		}
		seen[id] = true
		was, there, err := c.tree.before(id)
		if err != nil {
			return err
		}
		is, stays, err := c.tree.path(id)
		if err != nil {
			return err
		}
		if !there || !stays || was == is {
			continue
		}
		n, _, err := c.tree.stored(id)
		if err != nil {
			return err
		}
		changed := n.Rev > c.settling.seen
		if n.Kind == api.Folder {
			if changed, err = c.changedInside(id, c.settling.seen); err != nil {
				return err
			}
		}
		if changed {
			n.Path = was
			return stale(n)
		}
	}
	return nil
}

// ask sets the commit aside until a person decides, as a rule says.
func (c *commit) ask(req api.CommitRequest, hash []byte, v *rules.Verdict) (*api.Error, error) {
	t := c.t
	root, err := t.root(c.holder)
	if err != nil {
		return nil, err
	}
	keeper, err := t.keeper(c.holder, c.drive)
	if err != nil {
		return nil, err
	}
	_, asked, err := t.waiting(root, c.drive)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(req.Ops)
	if err != nil {
		return nil, err
	}
	ops := sha256.Sum256(encoded)
	// Someone who asks for the same again gets the same answer.
	var id string
	var same int64
	for _, open := range asked {
		if ok, err := t.get(`SELECT hold, n FROM held WHERE hold = ? AND token = ? AND ops = ? AND same = 0`, []any{open, c.holder, ops[:]}, &id, &same); err != nil {
			return nil, err
		} else if ok {
			break
		}
	}
	request := []byte{}
	if same == 0 {
		if request, err = json.Marshal(askedRequest{req, c.seq - 1}); err != nil {
			return nil, err
		}
		if len(asked) >= maxAsked {
			return nil, api.Errorf(api.CodeFull, "%d changes that this agent asked for already wait for a person, and no more can. Ask them to approve or refuse some, then try again.", len(asked))
		}
	}
	if err := t.roomToWait(root, c.drive, len(request)); err != nil {
		return nil, err
	}
	if same != 0 {
		return v.Held(id), t.hold(id, c, req.Key, hash, request, ops[:], same)
	}
	content, err := c.contentWaits(req)
	if err != nil {
		return nil, err
	}
	id = newID("hold")
	var actor, rule, paths []byte
	if actor, err = json.Marshal(c.actor); err == nil {
		if rule, err = json.Marshal(v.Rule); err == nil {
			paths, err = json.Marshal(v.Paths)
		}
	}
	if err != nil {
		return nil, err
	}
	if err := t.exec(`INSERT INTO holds (id, drive, token, actor, message, files, paths, commits, created, bytes, reason, rule) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?)`,
		id, c.drive, keeper, actor, names.Text(req.Message), v.Files, paths, c.now.UnixNano(), content, api.HeldByRule, rule); err != nil {
		return nil, err
	}
	t.onCommit(func() { c.s.hub.held(c.drive) })
	return v.Held(id), t.hold(id, c, req.Key, hash, request, ops[:], 0)
}

func (d *Drive) Held(ctx context.Context, id string) (api.HeldDetail, error) {
	var detail api.HeldDetail
	decides := false
	if err := d.view(ctx, func(a access) (err error) {
		decides = a.decides() && a.write
		detail, err = a.held(id)
		return err
	}); err != nil || !decides {
		return detail, err
	}
	// The hold is carried out and taken back, so that what is shown is what a yes does.
	err := d.mergingHeld(ctx, func(t *txn, merges map[mergeKey]merged) error {
		by, err := d.access(t.conn)
		if err != nil {
			return err
		}
		if detail, err = by.held(id); err != nil {
			return err
		}
		tried := errors.New("tried")
		if err := t.attempt(func() error {
			result, work, err := d.carryOut(t, by, id, true, merges, &detail)
			if err != nil {
				return err
			}
			detail.Shows(work.mark.String(), result, work.goes)
			return tried
		}); err != tried {
			return err
		}
		return nil
	})
	return detail, err
}

// held reads what waits, without what a yes does.
func (a access) held(id string) (api.HeldDetail, error) {
	detail := api.HeldDetail{Commits: []api.HeldCommit{}}
	q, drive := a.tree.q, a.tree.drive
	var token string
	ok, err := q.get(`SELECT token FROM holds WHERE id = ? AND drive = ?`, []any{id, drive}, &token)
	if err != nil {
		return detail, err
	}
	if ok && !a.decides() {
		mine, err := q.keeper(a.holder, drive)
		if err != nil {
			return detail, err
		}
		ok = token == mine
	}
	if !ok {
		return detail, api.Errorf(api.CodeNotFound, "Nothing with that id is waiting. Someone may have decided it already.")
	}
	if err := q.each(`SELECT `+holdColumns+` FROM holds WHERE id = ?`, []any{id}, func(rows *sql.Rows) (bool, error) {
		var err error
		detail.Hold, err = readHold(rows.Scan)
		return true, err
	}); err != nil {
		return detail, err
	}
	return detail, q.each(`SELECT actor, request FROM held WHERE hold = ? AND same = 0 ORDER BY n`, []any{id}, func(rows *sql.Rows) (bool, error) {
		var actor, request []byte
		var one api.HeldCommit
		var req api.CommitRequest
		if err := rows.Scan(&actor, &request); err != nil {
			return false, err
		}
		err := errors.Join(json.Unmarshal(actor, &one.Actor), json.Unmarshal(request, &req))
		one.Message, one.Ops = names.Text(req.Message), api.Asked(req.Ops)
		detail.Commits = append(detail.Commits, one)
		return true, err
	})
}

// mayRead is holds that also lets those who decide see what waits.
func (a access) mayRead(hash string) (bool, error) {
	ok, err := a.holds(a.holder, hash)
	if err != nil || ok || !a.decides() {
		return ok, err
	}
	found := false
	err = a.tree.q.each(`SELECT request FROM held WHERE drive = ? AND instr(request, CAST(? AS BLOB)) > 0`, []any{a.tree.drive, hash}, func(rows *sql.Rows) (bool, error) {
		var request []byte
		var req api.CommitRequest
		if err := rows.Scan(&request); err != nil {
			return false, err
		}
		err := json.Unmarshal(request, &req)
		found = slices.ContainsFunc(req.Ops, func(op api.Op) bool { return op.Content != nil && slices.Contains(op.Content.Blocks, hash) })
		return !found, err
	})
	return found, err
}
