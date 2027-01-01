package vfs

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// Only one commit can be on its way at a time. Its request and nodes stay
// in memory. For new folders and entries deleted before the answer comes,
// keep just enough in the journal to look up the decision after a restart.
type unanswered struct {
	req   api.CommitRequest
	items []item
	held  bool // a folder batch held before a withdrawal or its retry

	Key     string          `json:"key"`
	Hash    []byte          `json:"hash"`
	Count   int             `json:"count"`
	Sent    int64           `json:"sent"`
	Session string          `json:"session,omitempty"` // who deleted them
	Gone    []deletedCreate `json:"gone"`

	// Only new folders and the files created in them. A separate file or
	// edit in the same commit can still go through after a refusal.
	Tree map[fsys.Ino]pendingCreate `json:"tree,omitzero"`

	// Operations that move an entry. Without the answer, news of our own
	// move looks like somebody else's and would undo a later rename here.
	Moves []int `json:"moves,omitempty"`
}

// Keep the submitted operation even after a new save releases this node
// from a pending refusal. An approval still names the original entry.
type pendingCreate struct {
	Index   int    `json:"i"`
	Path    string `json:"p"`
	Changed bool   `json:"c,omitempty"`
}

type deletedCreate struct {
	Index   int       `json:"index"`
	Path    string    `json:"path"`
	Folder  bool      `json:"folder,omitempty"`
	CID     string    `json:"cid,omitempty"`
	ModTime time.Time `json:"mod_time,omitzero"` // sent file stamp for an offline unlink
}

const (
	unansweredKey = "unanswered"
	answerLife    = 30 * 24 * time.Hour
)

// The caller holds f.mu through planning the journal update.
func (f *FS) sending(req api.CommitRequest, items []item, now time.Time) {
	u := &unanswered{req: req, items: items, Key: req.Key, Count: len(items), Sent: now.UnixNano()}
	f.flight = u
	// Folders precede their children. Use submitted paths, since a file
	// could have moved while another operation was being prepared.
	var dirs map[string]bool
	for i, it := range items {
		op := it.op
		if op.Kind == api.OpMove {
			u.Moves = append(u.Moves, i)
		}
		if op.Kind == api.OpMkdir {
			if dirs == nil {
				dirs = make(map[string]bool)
				u.Tree = make(map[fsys.Ino]pendingCreate)
			}
			dirs[op.Path] = true
			if n := it.n; n.shown() && n.ID == "" && !n.Private {
				// A folder has no content ID. Tie its inode to this receipt.
				n.SentTime = now.UTC()
				f.save(n)
			}
		} else if dirs == nil || op.Kind != api.OpPut || op.ID != "" || op.Base != 0 || !dirs[path.Dir(op.Path)] {
			continue
		}
		u.Tree[it.n.Ino] = pendingCreate{Index: i, Path: op.Path}
	}
	for _, it := range items {
		n := it.n
		if !n.shown() || n.Private {
			f.rememberDelete(n) // removed while preparing the commit
		} else if c, ok := u.Tree[n.Ino]; ok && (it.gen != n.gen || !u.samePlace(n, c) && f.path(n) != c.Path) {
			f.releasePath(n)
		}
	}
	if u.Tree != nil || len(u.Moves) != 0 {
		f.saveFlight()
	}
}

// A new save or rename releases just this inode and the ancestors it
// needs. An inherited change of path does not release any descendants.
func (f *FS) releasePath(n *node) bool {
	u := f.flight
	changed := false
	for ; n != nil && n != f.root; n = f.nodes[n.Parent] {
		if c, ok := u.Tree[n.Ino]; ok && !c.Changed {
			c.Changed = true
			u.Tree[n.Ino] = c
			changed = true
		}
	}
	return changed
}

// rememberDelete goes in the same journal transaction as removing the local node.
func (f *FS) rememberDelete(n *node) {
	if n.ID == "" && n.Create != nil {
		f.withdrawLater(n.Create)
		n.Create = nil
	}
	u := f.flight
	if u == nil || n.ID != "" {
		return
	}
	var gone deletedCreate
	if len(u.items) == 0 {
		// Only a visible unlink counts. A rename has already unhooked
		// its target. Use the sent content even after an edit or move.
		c, ok := u.Tree[n.Ino]
		if !ok || !n.shown() || n.Private {
			return
		}
		if n.Folder {
			// A mkdir can be the first operation. Its send stamp ties
			// this inode to the receipt even after a local rename.
			if !n.SentTime.Equal(stamp(u.Sent)) {
				return
			}
			gone = deletedCreate{Index: c.Index, Path: c.Path, Folder: true}
		} else {
			if c.Index <= 0 || !api.ValidHash(n.Sent) ||
				n.SentTime.IsZero() || !c.Changed && !u.samePlace(n, c) {
				return
			}
			if !c.Changed && f.path(n) != c.Path {
				// Only an ancestor moved. samePlace checked the name and
				// original parent path. Check the parent inode's stamp too.
				if p := f.nodes[n.Parent]; p == nil || !p.SentTime.Equal(stamp(u.Sent)) {
					return
				}
			}
			gone = deletedCreate{Index: c.Index, Path: c.Path, CID: n.Sent, ModTime: n.SentTime}
		}
	} else {
		i := slices.IndexFunc(u.items, func(it item) bool {
			return it.n == n && it.op.ID == "" && it.op.Base == 0 && (it.op.Kind == api.OpMkdir || it.op.Kind == api.OpPut)
		})
		if i < 0 {
			return
		}
		it := u.items[i]
		gone = deletedCreate{Index: i, Path: it.op.Path, Folder: it.op.Kind == api.OpMkdir, CID: it.cid}
	}
	if slices.ContainsFunc(u.Gone, func(g deletedCreate) bool { return g.Index == gone.Index }) {
		return
	}
	u.Session = f.opt.Session
	delete(u.Tree, n.Ino)
	u.Gone = append(u.Gone, gone)
	f.saveFlight()
}

func (f *FS) saveFlight() {
	u := f.flight
	if len(u.Hash) == 0 {
		hash, err := u.req.RequestHash()
		if err != nil {
			return // the request cannot have been sent
		}
		u.Hash = hash[:]
	}
	data, _ := json.Marshal(u)
	f.journal.set(unansweredKey, string(data))
}

func (f *FS) pendingDeletes() []deletedCreate {
	if f.flight == nil {
		return nil
	}
	return f.flight.Gone
}

func (f *FS) answered() {
	if f.flight != nil && len(f.flight.Hash) != 0 {
		f.journal.set(unansweredKey, "")
	}
	if u := f.flight; u != nil && len(u.items) == 1 {
		if n := f.byID[u.items[0].op.ID]; n != nil && n.Edit != nil && n.Edit.Key == u.Key && n.Edit.Hold == "" {
			n.Edit = nil // it does not wait
			f.save(n)
		}
	}
	f.flight = nil
}

// An incomplete or expired record is never a reason to delete anything.
func loadUnanswered(meta map[string]string) *unanswered {
	u := &unanswered{}
	if json.Unmarshal([]byte(meta[unansweredKey]), u) != nil || u.Key == "" || len(u.Hash) != sha256.Size ||
		u.Count < 1 || u.Count > api.MaxOps || time.Since(stamp(u.Sent)).Abs() > answerLife ||
		len(u.Gone) == 0 && u.Tree == nil && len(u.Moves) == 0 || len(u.Tree)+len(u.Gone)+len(u.Moves) > u.Count {
		return nil
	}
	seen := make([]bool, u.Count)
	for _, i := range u.Moves {
		if i < 0 || i >= u.Count || seen[i] {
			return nil
		}
		seen[i] = true
	}
	for ino, c := range u.Tree {
		if ino <= fsys.Root || c.Path == "" || c.Index < 0 || c.Index >= u.Count || seen[c.Index] {
			return nil
		}
		seen[c.Index] = true
	}
	slices.SortFunc(u.Gone, func(a, b deletedCreate) int { return cmp.Compare(a.Index, b.Index) })
	for _, g := range u.Gone {
		if g.Index < 0 || g.Index >= u.Count || seen[g.Index] ||
			g.Path == "" || g.Folder && g.CID != "" || !g.Folder && !api.ValidHash(g.CID) {
			return nil
		}
		seen[g.Index] = true
	}
	return u
}

func (u *unanswered) deletedFile() bool {
	return u.Count == 1 && len(u.Gone) == 1 && !u.Gone[0].Folder
}

// A deleted create must not be sent again. A lookup after a lost
// folder reply distinguishes a recorded refusal from a rule denial.
// Keep the normal retry for a lone folder superseded in the meantime.
func (u *unanswered) lookup(retry bool) bool {
	if len(u.Gone) != 0 && (u.deletedFile() || u.req.SplitRuleHold || u.Tree != nil) {
		return true
	}
	return retry && u.Tree != nil && (u.Count > 1 || !u.Tree[u.items[0].n.Ino].Changed)
}

// A missing answer can race the original submission. Give it one more
// read after a quiet interval. Neither request carries any operations.
func (f *FS) lookupDeletedFile(ctx context.Context, q api.CommitRequest) (api.CommitResult, error) {
	result, err := f.drive.Commit(ctx, q)
	if api.CodeOf(err) != api.CodeNotFound {
		return result, err
	}
	select {
	case <-ctx.Done():
		return api.CommitResult{}, ctx.Err()
	case <-time.After(quietSave):
		return f.drive.Commit(ctx, q)
	}
}

// recoverDeletes runs before taking any news after a restart. It must never send
// the original request, which could create a file that is already gone here.
func (f *FS) recoverDeletes(ctx context.Context, info api.DriveInfo) error {
	f.order.Lock()
	defer f.order.Unlock()
	if err := f.ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	u := f.flight
	sameDrive := info.ID == f.info.ID && info.Epoch == f.info.Epoch && info.Seq >= f.seq
	if !sameDrive && len(f.withdrawals) != 0 {
		f.withdrawals = nil
		f.saveWithdrawals()
	}
	f.mu.Unlock()
	if u == nil {
		return nil
	}

	var result api.CommitResult
	var err error
	if sameDrive && len(u.Hash) != 0 && time.Since(stamp(u.Sent)).Abs() <= answerLife {
		q := api.CommitRequest{Key: u.Key, AnswerFor: u.Hash}
		if u.Tree != nil || u.deletedFile() {
			result, err = f.lookupDeletedFile(ctx, q)
		} else {
			result, err = f.drive.Commit(ctx, q)
		}
		if u.Tree != nil && err != nil {
			result, err = f.folderAnswer(ctx, u, err)
		}
		if err != nil && (f.ctx.Err() != nil || transient(err)) {
			return err
		}
	}
	return f.recovered(ctx, u, result, err)
}

// A person may have decided before the held reply arrived. A conditional
// withdrawal returns that decision too. A shared request remains pending.
func (f *FS) folderAnswer(ctx context.Context, u *unanswered, err error) (api.CommitResult, error) {
	var result api.CommitResult
	var reply *api.Error
	if errors.As(err, &reply) && reply.Code == api.CodeHeld && u.Count > 1 {
		// Older drives can report not_found for a pending request, even
		// on a fresh lookup after a failed withdrawal. Keep the hold signal.
		u.held = true
		if q := withdrawal(u.Key, u.Hash, f.Drive().Epoch, reply.Hold, u.Count); q != nil {
			result, err = f.drive.Commit(ctx, *q)
		}
	}
	if !errors.As(err, &reply) {
		return result, err
	}
	var hold, message string
	switch {
	case reply.Code == api.CodeHeld && u.Count == 1:
		hold, message = reply.Hold, words(reply)
	case reply.Code == api.CodeForbidden && reply.Withdrawn == "":
		// A read-only token also gets forbidden on an exact lookup.
		info, check := f.drive.Info(ctx)
		if check != nil {
			return result, check
		}
		if was := f.Drive(); !info.Write || info.ID != was.ID || info.Epoch != was.Epoch {
			return result, err
		}
		hold, message = saidNo, saidNoWords
	default:
		return result, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for ino, c := range u.Tree {
		if n := f.dirty[ino]; !c.Changed && n != nil && n.ID == "" && n.shown() && !n.Private {
			n.Hold, n.problem, n.ruled = hold, message, nil
			f.save(n)
		}
	}
	return result, err
}

// The caller holds order. Even on a live retry, use the guarded delete
// with the original path and revision if approval beat the first lookup.
func (f *FS) recovered(ctx context.Context, u *unanswered, result api.CommitResult, err error) error {
	var moves map[fsys.Ino]api.Entry
	if err == nil && u.Tree != nil {
		var check error
		if moves, check = f.confirmMoves(ctx, u, result); check != nil {
			return check
		}
	}
	f.mu.Lock()
	for ino, e := range moves {
		if e.Kind == api.Folder {
			if n := f.movedFolder(u, ino, e); n != nil {
				// The feed can now match children under the same folder ID.
				n.remote(e)
				n.Mine = u.Sent
				f.byID[e.ID] = n
				f.mark(n, time.Now())
			}
		} else if n := f.dirty[ino]; u.moved(n) {
			f.claimMove(n, e, u.Sent)
		}
	}
	var held *api.Error
	if u.Tree != nil && err != nil {
		if u.Count > 1 && (u.held || api.CodeOf(err) != api.CodeNotFound) {
			f.alone = time.Now().Add(time.Minute)
		}
	} else if errors.As(err, &held) && held.Code == api.CodeHeld && u.deletedFile() {
		f.rememberHeld(u, held.Hold)
	} else if err != nil && len(u.Gone) != 0 && api.CodeOf(err) != api.CodeNotFound {
		f.opt.Log("cannot check the last save, leaving its files on the drive: %v", err)
	}
	f.answered()
	if err == nil && result.Seq > f.seq && len(result.Results) == u.Count {
		f.ownMoves(u, result)
		f.takeBack(ctx, u, result)
	}
	f.stir()
	f.unlock()
	return f.journal.flush(false)
}

// ownMoves takes over only the place. The revision and content come with the
// news, which can also hold what others did since.
func (f *FS) ownMoves(u *unanswered, result api.CommitResult) {
	for _, i := range u.Moves {
		res := result.Results[i]
		if n := f.byID[res.Entry.ID]; n != nil && res.Outcome == api.Applied {
			n.RParent, n.RName = res.Entry.Parent, res.Entry.Name
			f.markNews(n, time.Now())
		}
	}
}

// An edited file under a renamed folder has a different path but the
// same name and parent. Only recover a move of the file itself.
func (u *unanswered) moved(n *node) bool {
	if n == nil || n.Folder || n.Private || !n.shown() || n.ID != "" || !n.Dirty {
		return false
	}
	c := u.Tree[n.Ino]
	return c.Changed && !u.samePlace(n, c)
}

func (u *unanswered) samePlace(n *node, c pendingCreate) bool {
	return n.Name == path.Base(c.Path) && u.Tree[n.Parent].Path == path.Dir(c.Path)
}

type moveSource struct {
	Path string
	Rev  int64
}

// Keep the local content dirty until the guarded move succeeds. A peer
// can still change the source between the manifest read and the move.
func (f *FS) claimMove(n *node, e api.Entry, sent int64) {
	if e.ID == "" || f.byID[e.ID] != nil || n.Sent != e.CID || !n.SentTime.Equal(e.ModTime) {
		// Learn the peer's change before sending a separate file.
		f.current.Store(false)
		nudge(f.prod)
		return
	}
	n.remote(e)
	n.Base, n.Mine = e.Rev, sent
	n.MoveFrom = &moveSource{e.Path, e.Rev}
	f.byID[e.ID] = n
	f.mark(n, time.Now())
}

// Never rebase a recovered move onto somebody else's change. Give the
// remote entry its own node and send the local bytes as a new file.
func (f *FS) changedSource(n *node, now time.Time) bool {
	g := n.MoveFrom
	if n.ID == "" || !n.Lost && f.placed(n) {
		n.MoveFrom = nil
		f.save(n)
		return false
	}
	if !n.Lost && n.RRev == g.Rev && path.Join(f.serverFolder(n), n.RName) == g.Path {
		return false
	}
	n.MoveFrom = nil
	f.withdrawMove(n)
	if n.Lost {
		delete(f.byID, n.ID)
		n.ID, n.Lost = "", false
	} else {
		peer := f.newNode(rec{Mode: n.Mode})
		f.hand(n, peer)
		peer.sentFile, peer.Mine = sentFile{}, 0
		peer.show(now)
		f.shadows[peer.Ino] = peer
		f.mark(peer, now)
	}
	n.Base = 0
	f.mark(n, now)
	return true
}

// A live reply binds the original mkdir directly. After restart the
// stamped inode and indexed receipt must still refer to the same folder.
func (f *FS) movedFolder(u *unanswered, ino fsys.Ino, e api.Entry) *node {
	n := f.dirty[ino]
	c := u.Tree[ino]
	if len(u.items) != 0 || !c.Changed || c.Path != e.Path || f.byID[e.ID] != nil ||
		n == nil || !n.Folder || n.ID != "" || n.Private || !n.shown() ||
		!n.SentTime.Equal(stamp(u.Sent)) || f.path(n) == e.Path {
		return nil
	}
	return n
}

// The answer proves which entry we made, not who has changed it since.
// Check the current entry before binding a move, even on a delayed reply.
func (f *FS) confirmMoves(ctx context.Context, u *unanswered, result api.CommitResult) (map[fsys.Ino]api.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if result.Seq <= f.seq || len(result.Results) != u.Count {
		return nil, nil
	}
	var moves map[fsys.Ino]api.Entry
	for ino, c := range u.Tree {
		if !c.Changed {
			continue
		}
		res := result.Results[c.Index]
		e := res.Entry
		if res.Outcome != api.Applied || e.Deleted || e.ID == "" || e.Path != c.Path ||
			e.Rev != result.Seq || f.byID[e.ID] != nil {
			continue
		}
		var current api.Entry
		var err error
		switch e.Kind {
		case api.Folder:
			lookup, ok := f.drive.(interface {
				StatID(context.Context, string) (api.Entry, error)
			})
			if !ok || f.movedFolder(u, ino, e) == nil {
				continue
			}
			f.mu.Unlock()
			current, err = lookup.StatID(ctx, e.ID)
			f.mu.Lock()
		case api.File:
			n := f.dirty[ino]
			if !u.moved(n) || f.path(n) == c.Path || !api.ValidHash(e.CID) || n.Sent != e.CID ||
				n.SentTime.IsZero() || !n.SentTime.Equal(e.ModTime) {
				continue
			}
			f.mu.Unlock()
			var manifest api.Manifest
			manifest, err = f.drive.Manifest(ctx, e.ID, 0)
			f.mu.Lock()
			current = manifest.Entry
		default:
			continue
		}
		if err != nil && (ctx.Err() != nil || transient(err)) {
			return nil, err
		}
		if err != nil || current.Deleted || current.Kind != e.Kind || current.ID != e.ID || current.Rev != e.Rev {
			continue
		}
		// Renaming an ancestor changes the folder's path without
		// changing its name or parent. File moves require the exact path.
		if e.Kind == api.Folder {
			if current.Parent != e.Parent || current.Name != e.Name {
				continue
			}
		} else if current.Path != e.Path || current.CID != e.CID {
			continue
		}
		if moves == nil {
			moves = make(map[fsys.Ino]api.Entry)
		}
		moves[ino] = e
	}
	return moves, nil
}

// takeBack uses the normal handling of a create answered after its local
// node disappeared. An unchanged result may belong to somebody else.
func (f *FS) takeBack(ctx context.Context, u *unanswered, result api.CommitResult) {
	now := time.Now()
	for _, g := range u.Gone {
		res := result.Results[g.Index]
		e := res.Entry
		if res.Outcome != api.Applied || e.Deleted || e.ID == "" || e.Rev != result.Seq || e.Path != g.Path ||
			e.CID != g.CID || !g.ModTime.IsZero() && !g.ModTime.Equal(e.ModTime) ||
			g.Folder && e.Kind != api.Folder || !g.Folder && e.Kind != api.File || f.byID[e.ID] != nil {
			continue
		}
		mode := uint32(0o644)
		if g.Folder {
			mode = 0o755
		}
		n := f.bind(ctx, &node{rec: rec{Folder: g.Folder, Mode: mode}}, e, now)
		f.made(n, res, stamp(u.Sent))
		if n.Gone {
			n.Session, n.WithdrawPath = u.Session, g.Path
			f.save(n)
		}
	}
	f.acked = max(f.acked, result.Seq)
	f.placeShadows()
}
