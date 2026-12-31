package store

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
	"github.com/bonito-labs/drive/internal/rules"
)

// apply applies a request in one transaction. Content is merged before that
// transaction starts, so a slow merge never holds up other writers.
func (d *Drive) apply(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	hash, err := req.RequestHash()
	if err != nil {
		return api.CommitResult{}, err
	}
	if req.WithdrawIf != nil {
		return d.withdraw(ctx, req)
	}
	// A retry is answered even when nothing can be written, such as on a full disk.
	var before api.CommitResult
	answered := false
	if err := d.view(ctx, func(a access) error {
		if !a.write {
			return readOnly()
		}
		q := a.tree.q
		before, answered, err = q.answered(d.n, a.holder, req.Key, hash[:])
		if err != nil || answered || req.AnswerFor == nil {
			return err
		}
		// Check both tables in one snapshot so a decision cannot fall between them.
		held, err := q.heldAlready(d.n, a.holder, req.Key, hash[:])
		if err != nil {
			return err
		}
		if held != nil {
			return held
		}
		return api.Errorf(api.CodeNotFound, "There is no recorded answer for that change.")
	}); err != nil || answered {
		return before, err
	}
	merges := map[mergeKey]merged{}
	for try := 0; ; try++ {
		var result api.CommitResult
		var held *api.Error
		err := d.s.write(ctx, func(t *txn) error {
			a, err := d.access(t.conn)
			if err != nil {
				return err
			}
			result, held, err = d.s.commit(t, a, req, hash[:], merges, try >= 8, nil)
			return err
		})
		var need *needMerge
		if !errors.As(err, &need) {
			if err == nil && held != nil {
				err = held
			}
			if err != nil {
				return api.CommitResult{}, err
			}
			return result, nil
		}
		m, err := d.s.merge(ctx, need)
		if err != nil {
			return api.CommitResult{}, d.s.fault(err)
		}
		merges[need.key] = m
	}
}

// commit applies a request, or sets it aside and says so in held. After an
// error nothing has been written. settling is set when a person approved it.
func (s *Store) commit(t *txn, a access, req api.CommitRequest, hash []byte, merges map[mergeKey]merged, mergeHere bool, settling *settling) (result api.CommitResult, held *api.Error, err error) {
	var none api.CommitResult
	drive := a.tree.drive
	if !a.write {
		return none, nil, readOnly()
	}
	if req.Key == "" || len(req.Key) > 200 || len(req.Ops) == 0 || len(req.Ops) > api.MaxOps {
		return none, nil, api.Errorf(api.CodeInvalid, "A commit needs a key of up to 200 bytes and between 1 and %d operations.", api.MaxOps)
	}
	if len(req.Reads) > api.MaxReads || len(req.Undoes) > api.MaxUndoes {
		return none, nil, api.Errorf(api.CodeInvalid, "A commit can name at most %d reads and take back at most %d commits.", api.MaxReads, api.MaxUndoes)
	}
	if len(req.Session) > 200 || len(req.Message) > 10000 {
		return none, nil, api.Errorf(api.CodeInvalid, "A session can be 200 bytes long and a message 10000.")
	}
	if done, ok, err := t.answered(drive, a.holder, req.Key, hash); err != nil || ok {
		return done, nil, err
	}
	if held, err := t.heldAlready(drive, a.holder, req.Key, hash); err != nil || held != nil {
		return none, held, err
	}
	for _, seq := range req.Undoes {
		seen := seq >= 1 && seq <= a.seq
		if seen && drive < 0 {
			if err := t.own(drive, seq); err != nil {
				return none, nil, err
			}
		}
		if seen && a.folder != "" {
			var err error
			if seen, err = a.seesCommit(seq); err != nil {
				return none, nil, err
			}
		}
		if !seen {
			return none, nil, api.Errorf(api.CodeInvalid, "There is no commit %d to take back.", seq)
		}
	}
	if slices.ContainsFunc(req.Ops, func(op api.Op) bool { return op.Content != nil }) {
		if err := s.room(); err != nil {
			return none, nil, err
		}
	}
	for i := range req.Ops {
		if settling != nil {
			req.Ops[i].Base = min(req.Ops[i].Base, settling.seen)
		} else if ahead, ok := api.Ahead(req.Ops[i].Base, a.seq).(*api.Error); ok {
			ahead.Op = i
			return none, nil, ahead
		}
	}
	reads, err := a.visible(req.Reads)
	if err != nil {
		return none, nil, err
	}
	past, err := names.Past(req.Past, a.actor.Kind)
	if err != nil {
		return none, nil, err
	}
	guard := drive > 0 && guards(a.actor.Kind, req.Deletes)
	undo := drive > 0 && len(req.Undoes) > 0
	c := &commit{
		s: s, t: t, tree: a.tree, scope: a.scope, drive: drive, holder: a.holder, seq: a.seq + 1, actor: a.actor, now: s.now().UTC(),
		past: past, counts: settling != nil || guard || undo, settling: settling,
		merges: merges, mergeHere: mergeHere, small: map[string][]byte{}, inline: map[string]int{}, lists: map[string][]string{},
	}
	if req.Session != "" {
		c.actor.Session = names.Line(req.Session)
	}
	result = api.CommitResult{Seq: a.seq}
	var sharedDelete bool
	for i, op := range req.Ops {
		skipped, before := c.skipped, len(c.gone)
		c.op = i
		done, err := c.apply(op)
		if refusal, ok := c.skipped.(*api.Error); ok && skipped == nil {
			refusal.Op = i
		}
		if err != nil {
			var refusal *api.Error
			if errors.As(err, &refusal) {
				refusal.Op = i
			}
			return none, nil, err
		}
		if !sharedDelete && settling == nil && req.Deletes == api.GuardHold && op.Kind == api.OpDelete && op.ID != "" && op.Path != "" {
			if sharedDelete, err = c.takesBackShared(c.gone[before:]); err != nil {
				return none, nil, err
			}
		}
		result.Results = append(result.Results, done)
	}
	if undo {
		if err := c.checkSharedUndo(req.SharedUndo); err != nil {
			return none, nil, err
		}
	}
	if err := c.fits(false); err != nil {
		return none, nil, err
	}
	if settling != nil {
		// With nothing of it left to do, the commit is refused as a whole.
		if c.skipped != nil && len(c.log) == 0 {
			return none, nil, c.skipped
		}
		if settling.rule {
			if err := c.movesWhatWasSeen(); err != nil {
				return none, nil, err
			}
		}
		settling.log, settling.gone = c.log, c.gone
		for _, f := range c.gone {
			delete(settling.kept, f.ID)
		}
	} else {
		verdict, err := c.judge()
		if err != nil {
			return none, nil, err
		}
		switch verdict.Effect() {
		case api.RuleRefuse:
			return none, nil, verdict.Refusal()
		case api.RuleHold, api.RulePropose:
			if req.SplitRuleHold && rules.SeparateFiles(req, result.Results) {
				return none, nil, api.RetryEach()
			}
			held, err := c.ask(req, hash, verdict)
			return none, held, err
		}
		if guard && len(c.gone) > 0 {
			if held, err := c.guard(req, hash, sharedDelete); err != nil || held != nil {
				return none, held, err
			}
		}
	}
	if len(c.log) > 0 {
		if err := c.spendInline(); err != nil {
			return none, nil, err
		}
		if err := c.write(names.Text(req.Message), reads, req.Undoes); err != nil {
			return none, nil, err
		}
		result.Seq = c.seq
		t.onCommit(func() { s.hub.moved(drive, c.seq) })
	}
	if err := c.noteSharedCreates(req.Ops, result.Results); err != nil {
		return none, nil, err
	}
	done, err := json.Marshal(result)
	if err != nil {
		return none, nil, err
	}
	return result, nil, t.answer(drive, a.holder, req.Key, hash, done, false, s.keyTime())
}

func readOnly() error { return api.Errorf(api.CodeForbidden, "This access is read only.") }

// answered finds what a commit that this token sent before was told.
func (q *conn) answered(drive int64, token, key string, hash []byte) (result api.CommitResult, ok bool, err error) {
	var first, done []byte
	var refused bool
	if ok, err = q.get(`SELECT hash, result, refused FROM keys WHERE drive = ? AND token = ? AND key = ?`, []any{drive, token, key}, &first, &done, &refused); err != nil || !ok {
		return result, false, err
	}
	if string(first) != string(hash) {
		return result, true, api.Errorf(api.CodeKeyReused, "That commit key was already used for a different change.")
	}
	if done, err = lengthen(done); err != nil {
		return result, true, err
	}
	if refused {
		var refusal api.Error
		if err := json.Unmarshal(done, &refusal); err != nil {
			return result, true, err
		}
		return result, true, &refusal
	}
	return result, true, json.Unmarshal(done, &result)
}

func (t *txn) answer(drive int64, token, key string, hash, result []byte, refused bool, now time.Time) error {
	result, err := shorten(result)
	if err != nil {
		return err
	}
	return t.exec(`INSERT INTO keys (drive, token, key, hash, result, refused, time) VALUES (?, ?, ?, ?, ?, ?, ?)`, drive, token, key, hash, result, refused, now.UnixNano())
}

// shorten packs a long answer, which is JSON and so begins with a brace. That of
// a large commit takes a tenth of the space.
func shorten(answer []byte) ([]byte, error) {
	if len(answer) < 4<<10 {
		return answer, nil
	}
	var b bytes.Buffer
	b.WriteByte('z')
	w, _ := flate.NewWriter(&b, flate.BestSpeed)
	if _, err := w.Write(answer); err != nil {
		return nil, err
	}
	err := w.Close()
	return b.Bytes(), err
}

func lengthen(answer []byte) ([]byte, error) {
	if len(answer) == 0 || answer[0] != 'z' {
		return answer, nil
	}
	return io.ReadAll(flate.NewReader(bytes.NewReader(answer[1:])))
}

// commit collects the changes of one request. Nothing is written until every op is accepted.
type commit struct {
	*scope
	s         *Store
	t         *txn
	tree      *tree
	drive     int64
	holder    string
	seq       int64
	actor     api.Actor
	now       time.Time
	log       []record
	op        int                 // which op of the request is running
	added     int64               // bytes that the drive did not have
	small     map[string][]byte   // new blocks sent inline or made by a merge
	inline    map[string]int      // the size of each block sent inline
	lists     map[string][]string // blocks of new content by cid
	merges    map[mergeKey]merged
	mergeHere bool
	counts    bool   // whether deletes have to be counted
	gone      []node // files that this commit deletes, when counted
	settling  *settling
	skipped   error         // why an approved delete kept something
	ids       string        // what the ids of its new entries begin with
	updating  bool          // brings a draft up to date
	accepted  *api.Accepted // the draft that it comes from
	past      *api.Past
}

type record struct {
	op   api.OpKind
	n    node
	was  string
	prev int64
	by   int // the op of the request that made it
}

func (c *commit) save(op api.OpKind, n node, was string) (api.Entry, error) {
	old, _, err := c.tree.stored(n.ID)
	if err != nil {
		return api.Entry{}, err
	}
	n.Rev, n.Actor = c.seq, c.actor
	if n.Deleted {
		n.Path = was
		c.tree.put(n)
	} else {
		c.tree.put(n)
		if n.Path, _, err = c.tree.path(n.ID); err != nil {
			return api.Entry{}, err
		}
	}
	if op != api.OpDelete && !c.updating {
		if err := names.Allow(n.Path); err != nil {
			return api.Entry{}, err
		}
	}
	c.log = append(c.log, record{op: op, n: n, was: was, prev: old.Rev, by: c.op})
	return n.Entry, nil
}

func (c *commit) write(message string, reads []api.Read, undoes []int64) (err error) {
	t := c.t
	var accepted, past any
	if c.accepted != nil {
		data, _ := json.Marshal(c.accepted)
		accepted = string(data)
	}
	if c.past != nil {
		if past, err = json.Marshal(c.past); err != nil {
			return err
		}
	}
	if err := t.exec(`INSERT INTO commits (drive, seq, time, user, name, label, kind, session, message, reads, undoes, accepted, past)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.drive, c.seq, c.now.UnixNano(), c.actor.User, c.actor.Name, c.actor.Label, c.actor.Kind, c.actor.Session, message, packed(reads), packed(undoes), accepted, past); err != nil {
		return err
	}
	if c.drive < 0 && !c.updating {
		if err := c.draftChanged(); err != nil {
			return err
		}
	}
	if err := t.exec(`UPDATE drives SET seq = ? WHERE n = ?`, c.seq, c.drive); err != nil {
		return err
	}
	unseen, err := c.unseen()
	if err != nil {
		return err
	}
	if err := c.noteMade(); err != nil {
		return err
	}
	defer func() {
		if err == nil {
			err = t.grow(c.drive, c.added, unseen, c.scope.folder == "")
		}
	}()
	last := map[string]int{}
	for i, r := range c.log {
		last[r.n.ID] = i
	}
	for id, i := range last {
		if c.log[i].prev == 0 {
			continue
		}
		if old, existed, err := c.tree.stored(id); err != nil {
			return err
		} else if existed {
			if err := c.forgetSharedCreate(old.Entry); err != nil {
				return err
			}
			if err := t.exec(`UPDATE changes AS c SET until = ? WHERE c.drive = ? AND c.id = ? AND`+isNow, c.seq, c.drive, id); err != nil {
				return err
			}
		}
	}
	for i, r := range c.log {
		until := c.seq
		if last[r.n.ID] == i {
			until = forever
		}
		var cid any
		if r.n.Kind == api.File {
			cid = raw(r.n.CID)
			if blocks, ok := c.lists[r.n.CID]; ok {
				if err := c.use(r, blocks); err != nil {
					return err
				}
			}
		}
		if err := t.exec(`INSERT INTO changes (drive, seq, n, op, id, parent, name, fold, kind, size, cid, exec, mtime, deleted, copy_of, path, was, prev, until)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			c.drive, c.seq, i, r.op, r.n.ID, r.n.Parent, r.n.Name, names.Fold(r.n.Name), r.n.Kind, r.n.Size, cid, r.n.Exec,
			r.n.ModTime.UnixNano(), r.n.Deleted, r.n.CopyOf, r.n.Path, r.was, r.prev, until); err != nil {
			return err
		}
	}
	return c.touch()
}

// unseen is how much of the new content the drive has where the caller cannot
// see it. It takes no room, but has to fit like new content, or whether a commit
// fits would tell what the drive holds.
func (c *commit) unseen() (int64, error) {
	var total int64
	if c.updating || c.scope.folder == "" {
		return 0, nil
	}
	below := c.drive
	if c.tree.under != nil {
		below = c.tree.under.drive
	}
	had := map[string]bool{}
	for _, r := range c.log {
		for _, hash := range c.lists[r.n.CID] {
			if r.n.Kind != api.File || had[hash] {
				continue
			}
			had[hash] = true
			var size int64
			if ok, err := c.t.get(`SELECT size FROM blocks b WHERE hash = ? AND EXISTS (SELECT 1 FROM uses u WHERE u.block = b.n AND u.drive IN (?, ?))`,
				[]any{raw(hash), c.drive, below}, &size); err != nil {
				return 0, err
			} else if !ok {
				continue
			}
			if seen, err := c.scope.shows(hash); err != nil {
				return 0, err
			} else if !seen {
				total += size
			}
		}
	}
	return total, nil
}

// use records the content of a file and that the file holds its blocks.
func (c *commit) use(r record, blocks []string) error {
	if len(blocks) > 1 {
		list := make([]byte, 0, len(blocks)*sha256.Size)
		for _, hash := range blocks {
			list = append(list, raw(hash)...)
		}
		if err := c.t.exec(`INSERT INTO contents (cid, size, blocks) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, raw(r.n.CID), r.n.Size, list); err != nil {
			return err
		}
	}
	had := map[string]bool{}
	if r.prev != 0 && (c.tree.under == nil || r.prev > c.tree.under.seq) {
		old, _, err := c.tree.stored(r.n.ID)
		if err != nil {
			return err
		}
		before, err := c.t.blocksOf(old.CID)
		if err != nil {
			return err
		}
		for _, hash := range before {
			had[hash] = true
		}
	}
	for _, hash := range blocks {
		if had[hash] {
			continue
		}
		had[hash] = true
		if data, ok := c.small[hash]; ok {
			if err := keepSmall(c.t, hash, data); err != nil {
				return err
			}
		}
		var block, size int64
		var counted bool
		below := c.drive
		if c.tree.under != nil {
			below = c.tree.under.drive // what the drive has costs nothing
		}
		if ok, err := c.t.get(`SELECT n, size, EXISTS (SELECT 1 FROM uses u WHERE u.block = b.n AND u.drive IN (?, ?)) FROM blocks b WHERE hash = ?`,
			[]any{c.drive, below, raw(hash)}, &block, &size, &counted); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("block %s is not stored", hash)
		}
		if !counted {
			c.added += size
		}
		if err := c.t.exec(`INSERT INTO uses (block, drive, id) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, block, c.drive, r.n.ID); err != nil {
			return err
		}
	}
	return nil
}

// packed is a list as it is stored, or NULL when it is empty.
func packed[T any](list []T) any {
	if len(list) == 0 {
		return nil
	}
	data, _ := json.Marshal(list)
	return data
}

func raw(hash string) []byte {
	b, _ := hex.DecodeString(hash)
	return b
}

func (c *commit) writable(p string) error {
	if !c.sees(p) {
		return api.Errorf(api.CodeForbidden, "This access covers only %s.", c.scope.path)
	}
	return nil
}

func (c *commit) taken(n node) error {
	p, _, err := c.tree.path(n.ID)
	if err != nil {
		return err
	}
	if n.Rev == c.seq {
		before := *c.tree
		before.fresh, before.names = nil, nil
		old, ok, err := before.find(p)
		if err != nil {
			return err
		}
		if !ok || old.ID != n.ID {
			return api.Errorf(api.CodeExists, "An earlier operation in this commit already used %s.", p)
		}
		n = old
	}
	n.Path = p
	refusal := api.Errorf(api.CodeExists, "%s is already there.", p)
	if c.sees(p) {
		refusal.Current = &n.Entry
	}
	return refusal
}

func stale(n node) error {
	what := "changed"
	if n.Deleted {
		what = "was deleted"
	}
	refusal := api.Errorf(api.CodeStale, "%s %s since you read it. Read it again, then redo your change.", n.Path, what)
	refusal.Current = &n.Entry
	return refusal
}

// entryID makes an id. Those of one commit begin alike, so that the indexes on
// them grow in one place.
func (c *commit) entryID() string {
	if c.ids == "" {
		c.ids = newID("ent")[:len("ent_")+5]
	}
	return c.ids + newID("")[1:12]
}

func notFound() error { return api.Errorf(api.CodeNotFound, "There is nothing there.") }

// folder returns the id of the folder at p, making it and its parents.
func (c *commit) folder(p string) (string, error) {
	parent := api.RootID
	if p == "" {
		return parent, nil
	}
	at := ""
	for part := range strings.SplitSeq(p, "/") {
		at = strings.TrimPrefix(at+"/"+part, "/")
		n, ok, err := c.tree.child(parent, part)
		if err != nil {
			return "", err
		}
		if !ok {
			if err := c.writable(at); err != nil {
				return "", err
			}
			n = node{Entry: api.Entry{ID: c.entryID(), Parent: parent, Name: part, Kind: api.Folder, ModTime: c.now}}
			if _, err := c.save(api.OpMkdir, n, ""); err != nil {
				return "", err
			}
		} else if n.Kind != api.Folder || n.Name != part {
			err := c.taken(n)
			var refusal *api.Error
			if n.Kind == api.Folder && errors.As(err, &refusal) {
				refusal.Message += " Write its name the same way, with the same upper and lower case."
			}
			return "", err
		}
		parent = n.ID
	}
	return parent, nil
}

// target finds the entry an op names. A deleted entry is found by id only.
func (c *commit) target(op api.Op) (n node, ok bool, err error) {
	if op.Path != "" {
		if op.Path, err = names.Clean(op.Path); err != nil {
			return n, false, err
		}
	}
	if op.ID == "" {
		if op.Path == "" {
			return n, false, api.Errorf(api.CodeInvalid, "Name the entry by id or by path.")
		}
		if err := c.writable(op.Path); err != nil {
			return n, false, err
		}
		return c.tree.find(op.Path)
	}
	if n, ok, err = c.tree.node(op.ID); err != nil {
		return n, false, err
	} else if !ok {
		return n, false, notFound()
	}
	p, died, err := c.tree.last(op.ID)
	if err != nil {
		return n, false, err
	}
	n.Path, n.Deleted = p, died != 0
	if ok, err := c.has(op.ID, p, died); err != nil {
		return n, false, err
	} else if !ok {
		return n, false, notFound()
	}
	if n.Path, err = c.lastPath(op.ID, p, died); err != nil {
		return n, false, err
	}
	if op.Path != "" && op.Path != n.Path {
		return n, false, stale(n)
	}
	return n, true, nil
}

// base is the rev that Base must match: the one before this commit.
func (c *commit) base(n node) (int64, error) {
	old, _, err := c.tree.stored(n.ID)
	return old.Rev, err
}

func (c *commit) apply(op api.Op) (api.OpResult, error) {
	switch op.OnConflict {
	case "", api.Refuse, api.Merge, api.Copy:
	default:
		return api.OpResult{}, api.Errorf(api.CodeInvalid, "on_conflict must be refuse, merge or copy.")
	}
	switch op.Kind {
	case api.OpPut:
		return c.putFile(op)
	case api.OpMkdir:
		return c.mkdir(op)
	case api.OpMove:
		return c.move(op)
	case api.OpDelete:
		return c.delete(op)
	case api.OpRestore:
		return c.restore(op)
	case api.OpExpect:
		return c.expect(op)
	}
	return api.OpResult{}, api.Errorf(api.CodeInvalid, "%q is not a kind of change.", op.Kind)
}

func (c *commit) mkdir(op api.Op) (api.OpResult, error) {
	p, err := names.Clean(op.Path)
	if err != nil {
		return api.OpResult{}, err
	}
	if err := c.writable(p); err != nil {
		return api.OpResult{}, err
	}
	logged := len(c.log)
	id, err := c.folder(p)
	if err != nil {
		return api.OpResult{}, err
	}
	n, _, err := c.tree.node(id)
	n.Path = p
	if len(c.log) == logged {
		return api.OpResult{Outcome: api.Unchanged, Entry: n.Entry}, err
	}
	return api.OpResult{Outcome: api.Applied, Entry: n.Entry}, err
}

// content checks what a put sends and returns its blocks.
func (c *commit) content(content *api.Content) ([]string, error) {
	if content == nil || content.Size < 0 {
		return nil, api.Errorf(api.CodeInvalid, "A put needs content.")
	}
	if len(content.Blocks) == 0 {
		if int64(len(content.Inline)) != content.Size || len(content.Inline) > api.MaxInline {
			return nil, api.Errorf(api.CodeInvalid, "Inline content must match its size and be at most %d bytes.", api.MaxInline)
		}
		if content.Size == 0 {
			return nil, nil
		}
		hash := api.HashBlock(content.Inline)
		c.small[hash], c.inline[hash] = content.Inline, len(content.Inline)
		// The file may be saved already, so that nothing else would store it.
		if lost, err := c.t.lost(hash); err != nil {
			return nil, err
		} else if lost {
			if err := keepSmall(c.t, hash, content.Inline); err != nil {
				return nil, err
			}
		}
		return []string{hash}, nil
	}
	if content.Size > maxFileSize {
		return nil, api.Errorf(api.CodeTooLarge, "Files can be at most %d bytes.", int64(maxFileSize))
	}
	if int64(len(content.Blocks)) != api.BlockCount(content.Size) || len(content.Inline) > 0 {
		return nil, api.Errorf(api.CodeInvalid, "The blocks do not match the size.")
	}
	var missing []string
	checked := map[string]int64{}
	for i, hash := range content.Blocks {
		size, ok := checked[hash]
		if !ok {
			if !api.ValidHash(hash) {
				return nil, badHash()
			}
			var err error
			if size, err = c.held(hash); err != nil {
				return nil, err
			}
			checked[hash] = size
			if size < 0 {
				missing = append(missing, hash)
			}
		}
		if size >= 0 && size != api.BlockLen(content.Size, int64(i)) {
			return nil, api.Errorf(api.CodeInvalid, "The blocks do not match the size.")
		}
	}
	if len(missing) > 0 {
		refusal := api.Errorf(api.CodeMissing, "Send the missing blocks, then commit again.")
		refusal.Blocks = missing
		return nil, refusal
	}
	return content.Blocks, nil
}

// held returns the size of a block this caller may use, or -1.
func (c *commit) held(hash string) (int64, error) {
	if data, ok := c.small[hash]; ok {
		return int64(len(data)), nil
	}
	ok, err := c.scope.holds(c.holder, hash)
	if err != nil || !ok {
		return -1, err
	}
	if lost, err := c.t.lost(hash); err != nil || lost {
		return -1, err
	}
	size := int64(-1)
	_, err = c.t.get(`SELECT size FROM blocks WHERE hash = ?`, []any{raw(hash)}, &size)
	return size, err
}

func (c *commit) blocksOf(n node) ([]string, error) {
	if blocks, ok := c.lists[n.CID]; ok {
		return blocks, nil
	}
	return c.t.blocksOf(n.CID)
}

func (c *commit) putFile(op api.Op) (api.OpResult, error) {
	var none api.OpResult
	blocks, err := c.content(op.Content)
	if err != nil {
		return none, err
	}
	n, ok, err := c.target(op)
	if err != nil {
		return none, err
	}
	when := c.now
	if op.ModTime != nil {
		if year := op.ModTime.Year(); year < 1700 || year > 2250 {
			return none, api.Errorf(api.CodeInvalid, "The modification time is out of range.")
		}
		when = op.ModTime.UTC()
	}
	fill := func(n node, size int64, blocks []string) node {
		n.Size, n.CID, n.Exec, n.ModTime = size, api.ContentID(size, blocks), op.Exec, when
		c.lists[n.CID] = blocks
		return n
	}
	saves := op.OnConflict == api.Merge || op.OnConflict == api.Copy
	if !ok {
		if op.Base != 0 && !saves {
			return none, stale(node{Entry: api.Entry{Path: op.Path, Deleted: true}})
		}
		p, err := names.Clean(op.Path)
		if err != nil {
			return none, err
		}
		return c.create(p, fill(node{}, op.Content.Size, blocks), op.OnConflict)
	}
	if n.Kind != api.File {
		return none, c.taken(n)
	}
	want := fill(n, op.Content.Size, blocks)
	if n.Deleted {
		if !saves {
			return none, stale(n)
		}
		p := want.Path
		if other, used, err := c.at(p); err != nil {
			return none, err
		} else if used && op.OnConflict == api.Copy && other.Kind == api.File {
			return c.copyBeside(other, want)
		}
		e, err := c.revive(want, p)
		return api.OpResult{Outcome: api.Merged, Entry: e}, err
	}
	if want.CID == n.CID && want.Exec == n.Exec {
		return api.OpResult{Outcome: api.Unchanged, Entry: n.Entry}, nil
	}
	base, err := c.base(n)
	if err != nil {
		return none, err
	}
	if op.Base == base {
		e, err := c.save(api.OpPut, want, n.Path)
		return api.OpResult{Outcome: api.Applied, Entry: e}, err
	}
	why := ""
	if op.Base != 0 && saves {
		old, ok, err := c.t.version(c.drive, n.ID, op.Base)
		if err == nil && ok {
			// What a merge gives would tell what a version from outside said.
			ok, err = c.sawVersion(old, 0)
		}
		if err != nil {
			return none, err
		}
		if ok {
			m, err := c.merged(n, old, want)
			if err != nil {
				return none, err
			}
			if m.clear {
				if op.Exec == old.Exec {
					op.Exec = n.Exec
				}
				for hash, data := range m.small {
					c.small[hash] = data
				}
				want = fill(n, m.size, m.blocks)
				if want.CID == n.CID && want.Exec == n.Exec {
					return api.OpResult{Outcome: api.Unchanged, Entry: n.Entry}, nil
				}
				e, err := c.save(api.OpPut, want, n.Path)
				return api.OpResult{Outcome: api.Merged, Entry: e}, err
			}
			why = m.why
		}
	}
	if op.OnConflict == api.Copy {
		done, err := c.copyBeside(n, want)
		done.Reason = why
		return done, err
	}
	if op.Base == 0 {
		return none, c.taken(n)
	}
	return none, notMerged(n, why)
}

// notMerged is stale with what kept the two versions from being merged.
func notMerged(n node, why string) error {
	if why == "" {
		return stale(n)
	}
	refusal := api.Errorf(api.CodeStale, "%s changed since you read it. %s Read it again, then redo your change.", n.Path, why)
	refusal.Current = &n.Entry
	return refusal
}

// at finds what is in the way at a path, in any case.
func (c *commit) at(p string) (node, bool, error) {
	folder, name := names.Split(p)
	parent := api.RootID
	if folder != "" {
		n, ok, err := c.tree.find(folder)
		if err != nil || !ok {
			return node{}, false, err
		}
		parent = n.ID
	}
	n, ok, err := c.tree.child(parent, name)
	if ok {
		n.Path = strings.TrimPrefix(folder+"/"+n.Name, "/")
	}
	return n, ok, err
}

// copyBeside keeps content that could not go into n in a new file next to it.
func (c *commit) copyBeside(n, want node) (api.OpResult, error) {
	who := c.actor.Name
	if c.actor.Label != "" {
		who = c.actor.Label
	}
	folder, name := names.Split(n.Path)
	for i := 1; ; i++ {
		p := strings.TrimPrefix(folder+"/"+names.Conflict(name, who, c.now.Format(time.DateOnly), i), "/")
		other, used, err := c.at(p)
		if err != nil {
			return api.OpResult{}, err
		}
		if used {
			if other.CID == want.CID && other.Exec == want.Exec && other.Kind == api.File && other.CopyOf == n.ID {
				return api.OpResult{Outcome: api.Copied, Entry: n.Entry, Copy: &other.Entry}, nil
			}
			continue
		}
		if cut, ok := names.ConflictIn(folder, name, who, c.now.Format(time.DateOnly), i); ok {
			if other, used, err = c.at(cut); err != nil {
				return api.OpResult{}, err
			}
			if used {
				// Names that were cut can be the same for two files.
				if other.CID == want.CID && other.Exec == want.Exec && other.Kind == api.File && other.CopyOf == n.ID {
					return api.OpResult{Outcome: api.Copied, Entry: n.Entry, Copy: &other.Entry}, nil
				}
				continue
			}
			p = cut
		}
		want.CopyOf = n.ID
		done, err := c.create(p, want, api.Refuse)
		return api.OpResult{Outcome: api.Copied, Entry: n.Entry, Copy: &done.Entry}, err
	}
}

func (c *commit) create(p string, n node, onConflict api.OnConflict) (api.OpResult, error) {
	folder, name := names.Split(p)
	parent, err := c.folder(folder)
	if err != nil {
		return api.OpResult{}, err
	}
	if other, ok, err := c.tree.child(parent, name); err != nil {
		return api.OpResult{}, err
	} else if ok {
		if onConflict == api.Copy && other.Kind == api.File {
			other.Path = strings.TrimPrefix(folder+"/"+other.Name, "/")
			return c.copyBeside(other, n)
		}
		return api.OpResult{}, c.taken(other)
	}
	n.ID, n.Parent, n.Name, n.Kind, n.Deleted = c.entryID(), parent, name, api.File, false
	e, err := c.save(api.OpPut, n, "")
	return api.OpResult{Outcome: api.Applied, Entry: e}, err
}

func (c *commit) revive(n node, p string) (api.Entry, error) {
	if err := c.writable(p); err != nil {
		return api.Entry{}, err
	}
	folder, name := names.Split(p)
	parent, err := c.folder(folder)
	if err != nil {
		return api.Entry{}, err
	}
	if other, ok, err := c.tree.child(parent, name); err != nil {
		return api.Entry{}, err
	} else if ok {
		return api.Entry{}, c.taken(other)
	}
	n.Parent, n.Name, n.Deleted = parent, name, false
	return c.save(api.OpRestore, n, "")
}

func (c *commit) existing(op api.Op) (node, error) {
	n, ok, err := c.target(op)
	switch {
	case err != nil:
		return n, err
	case !ok:
		return n, notFound()
	case n.ID == c.scope.folder:
		return n, api.Errorf(api.CodeForbidden, "This access covers only what is in %s.", c.scope.path)
	}
	return n, nil
}

func (c *commit) move(op api.Op) (api.OpResult, error) {
	var none api.OpResult
	n, err := c.existing(op)
	if err != nil {
		return none, err
	}
	to, err := names.Clean(op.To)
	if err != nil {
		return none, err
	}
	if err := c.writable(to); err != nil {
		return none, err
	}
	if n.Deleted {
		return none, stale(n)
	}
	if err := c.into(op, to); err != nil {
		return none, err
	}
	from := n.Path
	if from == to {
		return api.OpResult{Outcome: api.Unchanged, Entry: n.Entry}, nil
	}
	if base, err := c.base(n); err != nil {
		return none, err
	} else if op.Base != base {
		return none, stale(n)
	}
	if names.Within(to, from) {
		return none, api.Errorf(api.CodeInvalid, "A folder cannot move into itself.")
	}
	folder, name := names.Split(to)
	parent, err := c.folder(folder)
	if err != nil {
		return none, err
	}
	if other, ok, err := c.tree.child(parent, name); err != nil {
		return none, err
	} else if ok && other.ID != n.ID {
		return none, c.taken(other)
	}
	n.Parent, n.Name = parent, name
	e, err := c.save(api.OpMove, n, from)
	return api.OpResult{Outcome: api.Applied, Entry: e}, err
}

func (c *commit) delete(op api.Op) (api.OpResult, error) {
	var none api.OpResult
	n, err := c.existing(op)
	if err != nil {
		if c.settling != nil && api.CodeOf(err) == api.CodeStale && !n.Deleted {
			return c.keepHeld(n, err)
		}
		return none, err
	}
	if n.Deleted {
		return api.OpResult{Outcome: api.Unchanged, Entry: n.Entry}, nil
	}
	if n.Kind == api.File {
		if base, err := c.base(n); err != nil {
			return none, err
		} else if op.Base != base {
			if c.settling != nil {
				return c.keepHeld(n, stale(n))
			}
			return none, stale(n)
		}
	} else if c.settling != nil {
		return c.deleteUnchanged(n, op.Base)
	} else if changed, err := c.changedInside(n.ID, op.Base); err != nil {
		return none, err
	} else if changed {
		return none, stale(n)
	} else if changed, err = c.changedMovedIn(n, op.Base); err != nil {
		return none, err
	} else if changed {
		return none, stale(n)
	}
	files := 0
	if c.counts || n.Kind == api.Folder {
		if err := c.filesIn(n, func(f node) bool {
			if files++; c.counts {
				c.gone = append(c.gone, f)
			}
			return true
		}); err != nil {
			return none, err
		}
	}
	folder := n.Kind == api.Folder
	n.Deleted = true
	e, err := c.save(api.OpDelete, n, n.Path)
	result := api.OpResult{Outcome: api.Applied, Entry: e}
	if folder {
		result.Files = &files
	}
	return result, err
}

// changedMovedIn is changedInside for the folders that this commit has moved
// into n.
func (c *commit) changedMovedIn(n node, after int64) (bool, error) {
	for _, r := range c.log {
		if r.op != api.OpMove || r.n.Kind != api.Folder {
			continue
		}
		p, there, err := c.tree.path(r.n.ID)
		if err != nil {
			return false, err
		}
		if there && names.Within(p, n.Path) {
			if changed, err := c.changedInside(r.n.ID, after); err != nil || changed {
				return changed, err
			}
		}
	}
	return false, nil
}

func (c *commit) restore(op api.Op) (api.OpResult, error) {
	var none api.OpResult
	n, err := c.existing(op)
	if err != nil {
		return none, err
	}
	if base, err := c.base(n); err != nil {
		return none, err
	} else if op.Base != base {
		return none, stale(n)
	}
	from, deleted := n.Path, n.Deleted
	if op.RestoreRev != 0 && n.Kind == api.File {
		old, err := c.scope.revision(n.ID, op.RestoreRev)
		if err != nil {
			return none, err
		}
		if !deleted && old.CID == n.CID && old.Exec == n.Exec {
			return api.OpResult{Outcome: api.Unchanged, Entry: n.Entry}, nil
		}
		n.Size, n.CID, n.Exec, n.ModTime = old.Size, old.CID, old.Exec, old.ModTime
	} else if !deleted {
		return api.OpResult{Outcome: api.Unchanged, Entry: n.Entry}, nil
	}
	if !deleted {
		e, err := c.save(api.OpRestore, n, from)
		return api.OpResult{Outcome: api.Applied, Entry: e}, err
	}
	to := from
	if op.To != "" {
		if to, err = names.Clean(op.To); err != nil {
			return none, err
		}
		if err := c.into(op, to); err != nil {
			return none, err
		}
	}
	e, err := c.revive(n, to)
	return api.OpResult{Outcome: api.Applied, Entry: e}, err
}

// expect refuses the commit unless a folder is still where the caller saw it.
func (c *commit) expect(op api.Op) (api.OpResult, error) {
	var none api.OpResult
	if op.ID == "" || op.Path == "" || op.Base != 0 || op.Content != nil {
		return none, api.Errorf(api.CodeInvalid, "Name the folder by id and path. Use base 0 and no content.")
	}
	n, _, err := c.target(op)
	if err != nil {
		return none, err
	}
	if n.Kind != api.Folder {
		return none, api.Errorf(api.CodeInvalid, "Only a folder can be expected.")
	}
	if n.Deleted {
		return none, stale(n)
	}
	return api.OpResult{Outcome: api.Unchanged, Entry: n.Entry}, nil
}

// into refuses a place that is not in the folder that an op names.
func (c *commit) into(op api.Op, to string) error {
	if op.Folder == "" {
		return nil
	}
	path, _ := names.Split(to)
	folder := node{Entry: api.Entry{ID: api.RootID}}
	if path != "" {
		var err error
		if folder, _, err = c.tree.find(path); err != nil {
			return err
		}
	}
	if folder.ID != op.Folder {
		return api.Errorf(api.CodeStale, "The folder %s was renamed, moved or deleted. Look at the drive again.", path)
	}
	return nil
}
