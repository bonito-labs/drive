package vfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// A single-file save can outlive its node and other commits. Keep its
// receipt on the node until unlink, then separately from the next save.
type heldSave struct {
	Drive, Epoch, Key, Hold, Path string
	Hash                          []byte
	Sent                          int64
	MoveBase                      int64 `json:"move_base,omitempty"`
	wait, restored                bool
	next                          time.Time
}

const withdrawalsKey = "withdrawals"

// A replacement can withdraw only the exact, unshared request it supersedes.
// The request carries no file contents and no operations to apply.
func withdrawal(key string, hash []byte, epoch, hold string, count int) *api.CommitRequest {
	if key == "" || len(hash) != sha256.Size || epoch == "" || hold == "" || count == 0 {
		return nil
	}
	w := &api.SaveWithdrawal{Epoch: epoch, Hold: hold, Replan: true, Obsolete: make([]int, count)}
	for i := range w.Obsolete {
		w.Obsolete[i] = i + 1
	}
	return &api.CommitRequest{Key: key, AnswerFor: hash, WithdrawIf: w}
}

func (h *heldSave) withdrawal() *api.CommitRequest {
	return withdrawal(h.Key, h.Hash, h.Epoch, h.Hold, 1)
}

func (f *FS) loadWithdrawals(meta map[string]string) {
	var list []*heldSave
	if json.Unmarshal([]byte(meta[withdrawalsKey]), &list) == nil {
		for _, h := range list {
			if h.valid() {
				h.restored = true
				f.withdrawals = append(f.withdrawals, h)
			}
		}
	}
}

func (h *heldSave) valid() bool {
	return h != nil && h.Drive != "" && h.Epoch != "" && h.Path != "" &&
		h.Key != "" && len(h.Hash) == sha256.Size && time.Since(stamp(h.Sent)).Abs() <= answerLife
}

func (f *FS) saveWithdrawals() {
	data, _ := json.Marshal(f.withdrawals)
	f.journal.set(withdrawalsKey, string(data))
	f.stir()
}

func (f *FS) withdrawLater(h *heldSave) {
	if h.valid() {
		f.withdrawals = append(f.withdrawals, h)
		f.saveWithdrawals()
		nudge(f.wake)
	}
}

// Called under mu before answering the flight. A deletion can race the
// held reply on either side of that lock.
func (f *FS) rememberHeld(u *unanswered, hold string) {
	if u == nil || u.Count != 1 || hold == "" {
		return
	}
	h := &heldSave{Drive: f.info.ID, Epoch: f.info.Epoch, Key: u.Key, Hold: hold, Sent: u.Sent}
	if u.deletedFile() {
		h.Path, h.Hash = u.Gone[0].Path, u.Hash
		f.withdrawLater(h)
		return
	}
	if len(u.items) != 1 {
		return
	}
	it := u.items[0]
	if it.op.Kind == api.OpPut && it.op.ID != "" {
		if hash, err := u.req.RequestHash(); err == nil {
			h.Hash = hash[:]
			f.keepEdit(it, h)
		}
		return
	}
	if it.op.Kind != api.OpPut || it.op.ID != "" || it.op.Base != 0 {
		return
	}
	n := it.n
	hash, err := u.req.RequestHash()
	if err != nil || n.ID != "" || !n.shown() || n.Private {
		return
	}
	h.Path, h.Hash = it.op.Path, hash[:]
	if old := n.Create; old != nil && old.Hold != hold {
		f.withdrawLater(old)
	}
	n.Create = h
	// Superseding this save must not settle a whole shared hold.
	n.ruled = nil
}

// keepEdit puts the receipt of a held edit on the node that has the entry now,
// also if the file was deleted or replaced before the answer came.
func (f *FS) keepEdit(it item, h *heldSave) {
	n := f.byID[it.op.ID]
	if n == nil || !f.isDirty(n) {
		return
	}
	h.Path = f.label(n)
	if old := n.Edit; old != nil && old.Key != h.Key {
		// Once an answer came, keepRuled takes back what this node waited for last.
		if h.Hold == "" || old.Hold == "" || n.ruled == nil || old.Hold != n.ruled.WithdrawIf.Hold {
			f.withdrawLater(old)
		}
	}
	n.Edit = h
	f.save(n)
}

// unansweredEdit notes an edit whose answer is still on its way, before its
// entry leaves the node. The mount can close before the answer comes.
func (f *FS) unansweredEdit(n *node) {
	u := f.flight
	if u == nil || len(u.items) != 1 || u.items[0].n != n || u.items[0].op.Kind != api.OpPut || n.ID == "" || u.items[0].op.ID != n.ID {
		return
	}
	if hash, err := u.req.RequestHash(); err == nil {
		f.keepEdit(u.items[0], &heldSave{Drive: f.info.ID, Epoch: f.info.Epoch, Key: u.Key, Hash: hash[:], Sent: u.Sent})
	}
}

// noteEdit keeps what it takes to look up the answer to an edit, in case the
// mount closes before it hears it. answered drops it if nothing waits.
func (f *FS) noteEdit(req api.CommitRequest, it item, now time.Time) {
	n := it.n
	if it.op.Kind != api.OpPut || n.ID == "" || it.op.ID != n.ID || n.Edit != nil && n.Edit.Hold != "" {
		return
	}
	if hash, err := req.RequestHash(); err == nil {
		n.Edit = &heldSave{Drive: f.info.ID, Epoch: f.info.Epoch, Key: req.Key, Hash: hash[:], Path: f.label(n), Sent: now.UnixNano()}
		f.save(n)
	}
}

// lookupLostEdit checks an unanswered edit before restoring a deleted file.
// An answer of any kind means we should first account for the earlier save.
// The caller holds order.
func (f *FS) lookupLostEdit(ctx context.Context, it item) (bool, error) {
	if it.op.Kind != api.OpPut || it.op.ID == "" {
		return false, nil
	}
	n := it.n
	f.mu.Lock()
	h := n.Edit
	ask := n.Lost && h.valid() && h.Hold == "" && h.Drive == f.info.ID && h.Epoch == f.info.Epoch
	f.mu.Unlock()
	if !ask {
		return false, nil
	}
	result, err := f.lookupDeletedFile(ctx, api.CommitRequest{Key: h.Key, AnswerFor: h.Hash})
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	var reply *api.Error
	switch {
	case err == nil:
	case !errors.As(err, &reply):
		return true, err
	case reply.Code == api.CodeNotFound || reply.Code == api.CodeInvalid:
		return false, nil
	case reply.Code == api.CodeForbidden:
		// Losing write access is not a decision on the edit.
		info, infoErr := f.drive.Info(ctx)
		if infoErr != nil {
			return true, infoErr
		}
		if !info.Write || info.ID != h.Drive || info.Epoch != h.Epoch {
			return true, err
		}
	case reply.Code != api.CodeHeld || reply.Hold == "":
		return true, err
	}
	f.mu.Lock()
	if !f.stands(it) || n.Edit != h || n.gen != it.gen || !n.Lost {
		f.mu.Unlock()
		return true, nil
	}
	switch {
	case err == nil && result.Seq > f.seq:
		f.mu.Unlock()
		f.order.Unlock()
		err := f.catchUp(ctx)
		f.order.Lock()
		return true, err
	case err == nil:
		n.Hold, n.problem, n.Edit = keptAfterDelete, deletedWords, nil
	case reply.Code == api.CodeHeld:
		h.Hold, n.Hold, n.problem = reply.Hold, reply.Hold, words(reply)
		n.ruled = h.withdrawal()
	default:
		n.Hold, n.problem, n.Edit = saidNo, saidNoWords, nil
	}
	f.save(n)
	f.stir()
	f.mu.Unlock()
	return true, f.journal.flush(false)
}

// withdrawEdit takes back the held edit of a file that was deleted here and is
// gone from the drive. Approving the edit later would bring the file back. If a
// person has to decide about the delete, the edit goes on waiting as well: it
// can be all that is left of what was saved.
func (f *FS) withdrawEdit(n *node) {
	f.withdrawLater(n.Edit)
	n.Edit = nil
}

// A second move can return the entry to its original place without a
// commit. Remember to retire the first request even in that case.
func (f *FS) withdrawMove(n *node) {
	if n.Move != nil {
		f.withdrawLater(n.Move)
		n.Move, n.ruled = nil, nil
	}
}

// A restart forgets the retry delay. A ready single-file replacement
// may still need this hold. Do not wait for an open or stalled writer.
func (f *FS) restoredSave(h *heldSave) (time.Time, bool) {
	if h.restored && len(f.dirty) == 1 {
		for _, n := range f.dirty {
			if n.ID == "" && n.Hold == "" && n.Dirty && n.shown() && f.path(n) == h.Path {
				due := f.due(n)
				return due, !due.After(n.since.Add(quietSave))
			}
		}
	}
	return time.Time{}, false
}

// Reusing a pending save under a new key would make it shared with
// ourselves, so even a later deletion could no longer withdraw it.
// The caller holds order. Only a read can tell if a lost withdrawal won.
func (f *FS) reuseHeldCreate(ctx context.Context, it item) (bool, error) {
	if it.op.Kind != api.OpPut || it.op.ID != "" || it.op.Base != 0 {
		return false, nil
	}
	f.mu.Lock()
	n := it.n
	matches := func(h *heldSave) bool {
		if !h.valid() || h.Path != it.op.Path || h.Drive != f.info.ID || h.Epoch != f.info.Epoch {
			return false
		}
		req := api.CommitRequest{Key: h.Key, Session: it.session, Ops: []api.Op{it.op}}
		hash, err := req.RequestHash()
		return err == nil && bytes.Equal(hash[:], h.Hash)
	}
	h := n.Create
	if !matches(h) {
		i := slices.IndexFunc(f.withdrawals, matches)
		if i < 0 {
			f.mu.Unlock()
			return false, nil
		}
		h = f.withdrawals[i]
	}
	f.mu.Unlock()

	_, err := f.drive.Commit(ctx, api.CommitRequest{Key: h.Key, AnswerFor: h.Hash})
	if transient(err) || ctx.Err() != nil {
		return true, err
	}
	f.mu.Lock()
	if !f.stands(it) || n.gen != it.gen || n.MTime != it.op.ModTime.UnixNano() {
		f.mu.Unlock()
		return true, nil
	}
	var reply *api.Error
	if !errors.As(err, &reply) || reply.Code != api.CodeHeld || reply.Hold != h.Hold {
		f.mu.Unlock()
		return false, nil
	}
	if n.Create != h {
		f.withdrawals = slices.DeleteFunc(f.withdrawals, func(w *heldSave) bool { return w == h })
		f.saveWithdrawals()
		f.withdrawLater(n.Create)
		n.Create = h
		h.next = time.Time{}
	}
	n.sentFile = sentFile{Sent: it.cid, SentTime: it.op.ModTime.UTC(), SentBy: it.session}
	n.Hold, n.ruled, n.problem = h.Hold, nil, words(reply)
	f.save(n)
	f.stir()
	f.mu.Unlock()
	return true, f.journal.flush(false)
}

// The caller holds order. Flush the local deletion before attempting to
// withdraw. A lost response always starts over with a read-only lookup.
func (f *FS) withdrawSave(ctx context.Context, h *heldSave) error {
	if err := f.journal.flush(false); err != nil {
		return err
	}
	done := !h.valid() || h.Drive != f.info.ID || h.Epoch != f.info.Epoch
	if !done {
		done = f.checkWithdrawal(ctx, h)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if done {
		f.withdrawals = slices.DeleteFunc(f.withdrawals, func(w *heldSave) bool { return w == h })
		f.saveWithdrawals()
	} else {
		h.next = time.Now().Add(5 * time.Second)
	}
	return nil
}

func (f *FS) checkWithdrawal(ctx context.Context, h *heldSave) bool {
	q := api.CommitRequest{Key: h.Key, AnswerFor: h.Hash}
	result, err := f.lookupDeletedFile(ctx, q)
	var reply *api.Error
	if h.Hold == "" { // the answer got lost
		if api.CodeOf(err) == api.CodeNotFound {
			return true
		}
		if errors.As(err, &reply) && reply.Code == api.CodeHeld {
			f.mu.Lock()
			h.Hold = reply.Hold
			f.mu.Unlock()
		}
	}
	if errors.As(err, &reply) && reply.Code == api.CodeHeld && reply.Hold == h.Hold && !h.wait {
		q.WithdrawIf = &api.SaveWithdrawal{Epoch: h.Epoch, Hold: h.Hold, Obsolete: []int{1}, Replan: true}
		result, err = f.drive.Commit(ctx, q)
		if errors.As(err, &reply) && reply.Code == api.CodeHeld && reply.Hold == h.Hold {
			f.mu.Lock()
			h.wait = true // shared, or a server without conditional withdrawal
			f.stir()
			f.mu.Unlock()
		}
	}
	if err == nil && len(result.Results) == 1 {
		// The owner won. Another key can have the same Applied answer,
		// so leave this revision for the feed instead of deleting it.
		f.opt.Log("%s was decided before withdrawal; leaving the result on the drive", h.Path)
		return true
	}
	if !errors.As(err, &reply) {
		return false
	}
	switch reply.Code {
	case api.CodeStale:
		// Only a read of the original move's answer confirms it was
		// skipped. WithdrawIf can also return stale after a restore.
		if h.MoveBase == 0 || q.WithdrawIf != nil {
			return false
		}
	case api.CodeForbidden:
		if reply.Withdrawn != "" {
			return h.Hold == "" || reply.Withdrawn == h.Hold
		}
	default:
		return false
	}
	// Verify the same drive and a closed hold. Lost write access
	// can look like a refusal.
	info, err := f.drive.Info(ctx)
	if err != nil || !info.Write || info.ID != h.Drive || info.Epoch != h.Epoch {
		return false
	}
	holds, err := f.drive.Holds(ctx)
	return err == nil && !slices.ContainsFunc(holds, func(w api.Hold) bool { return w.ID == h.Hold })
}
