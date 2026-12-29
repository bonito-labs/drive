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
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/merge"
	"github.com/bonito-labs/drive/internal/names"
)

// Environment:
//
//	BONITO_FUZZ=10m   run the randomized tests for this long with new seeds
//	BONITO_SEED=n     start at this seed
//	BONITO_STRICT=1   do not tolerate the open findings listed in fzOpen

// fzOpen lists differences between the store and Mem that are known and
// harmless. The randomized tests step around them.
var fzOpen = map[string]bool{
	"replaced-content-block": true,
}

func fzTolerate(name string) bool { return fzOpen[name] && os.Getenv("BONITO_STRICT") == "" }

const (
	fzTop    = "p"
	fzGrant  = "p/g"
	fzFull   = 0
	fzScoped = 1
	fzReader = 2
)

var fzGrants = [3]apitest.Grant{
	{Actor: api.Actor{User: "usr_ada", Name: "Ada", Label: "laptop", Kind: api.DeviceToken}},
	{Actor: api.Actor{User: "usr_bob", Name: "Bob", Label: "studio", Kind: api.AgentToken}, Prefix: fzGrant},
	{Actor: api.Actor{User: "usr_cy", Name: "Cy", Label: "viewer", Kind: api.DeviceToken}, ReadOnly: true},
}

// fzClock is the one clock of both implementations.
type fzClock struct{ n atomic.Int64 }

func newClock() *fzClock {
	c := &fzClock{}
	c.n.Store(time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC).UnixNano())
	return c
}
func (c *fzClock) now() time.Time      { return time.Unix(0, c.n.Load()).UTC() }
func (c *fzClock) add(d time.Duration) { c.n.Add(int64(d)) }

func fzStore(t testing.TB, dir string, now func() time.Time) *Store {
	t.Helper()
	s, err := Open(dir, Options{Name: "test", Now: now, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A step is one thing a caller does. Entry ids and revs in it are symbols that
// refer to earlier steps, so that it still means something when steps are
// dropped: id "s3:1" is the second entry that step 3 made, rev -4 is the seq
// that step 3 produced.
type fzStep struct {
	Uid    int // stable across shrinking
	Caller int
	Kind   string // commit, retry, changed, settle
	Puts   [][]byte
	Req    api.CommitRequest
	Of     int // the step a retry repeats
	Hold   int // which waiting hold
	Yes    bool
}

func (s fzStep) String() string {
	who := []string{"full", "scoped(p/g,agent)", "readonly"}[s.Caller]
	switch s.Kind {
	case "retry", "changed":
		return fmt.Sprintf("#%d %s %s of #%d", s.Uid, who, s.Kind, s.Of)
	case "settle":
		return fmt.Sprintf("#%d full settle hold %d approve=%v", s.Uid, s.Hold, s.Yes)
	}
	req, _ := json.Marshal(s.Req)
	text := string(req)
	for _, op := range s.Req.Ops {
		if op.Content != nil && len(op.Content.Inline) > 0 {
			encoded, _ := json.Marshal(op.Content.Inline)
			text = strings.ReplaceAll(text, string(encoded), fmt.Sprintf("%q", op.Content.Inline))
		}
	}
	for _, p := range s.Puts {
		text += fmt.Sprintf(" +putblock(%s,%d bytes)", api.HashBlock(p)[:8], len(p))
	}
	return fmt.Sprintf("#%d %s %s", s.Uid, who, text)
}

type fzRev struct {
	id  string
	rev int64
}

// fzRun drives both implementations with the same steps.
type fzRun struct {
	t     *testing.T
	ctx   context.Context
	clock *fzClock
	s     *Store
	mem   *apitest.Mem
	m, d  [3]api.Drive // Mem and store, per caller

	m2s, s2m  map[string]string // entry ids
	hm2s      map[string]string // hold ids
	sym       map[string]string // symbol to Mem id
	rsym      map[string]string // Mem id to symbol
	ids       []string          // Mem ids in order of appearance
	paths     map[string]bool
	hashes    []string
	hashSeen  map[string]bool
	inside    map[fzRev]bool // revisions that were current while inside the grant
	deletedAt map[fzRev]bool
	insideH   map[string]bool
	blocksAt  map[fzRev][]string
	sent      map[string]bool // hashes the scoped caller uploaded or put
	seqOf     map[int]int64   // step uid to the seq it produced
	reqOf     map[int]fzSent
	grantID   [2]string // Mem ids of p and p/g
	seq       int64
	ops       int
	solo      bool      // no Mem: the store alone
	draftAt   int       // the step before which the store goes on in a draft, or 0
	parent    api.Drive // once it does, the drive
	forked    int64     // the seq where the draft began
	codes     map[api.Code]int
}

type fzSent struct {
	caller int
	req    api.CommitRequest // with Mem ids
}

func fzNewRun(t *testing.T, dir string, solo bool, draftAt int) *fzRun {
	r := &fzRun{t: t, ctx: context.Background(), clock: newClock(), mem: apitest.NewMem("test"),
		m2s: map[string]string{api.RootID: api.RootID, "": ""}, s2m: map[string]string{api.RootID: api.RootID, "": ""},
		hm2s: map[string]string{}, sym: map[string]string{}, rsym: map[string]string{}, paths: map[string]bool{},
		hashSeen: map[string]bool{}, inside: map[fzRev]bool{}, deletedAt: map[fzRev]bool{}, insideH: map[string]bool{}, blocksAt: map[fzRev][]string{},
		sent: map[string]bool{}, codes: map[api.Code]int{}, seqOf: map[int]int64{}, reqOf: map[int]fzSent{}}
	r.s = fzStore(t, dir, r.clock.now)
	r.mem.SetClock(r.clock.now)
	open := suite(r.s)
	r.solo, r.draftAt = solo, draftAt
	grants := fzGrants
	if draftAt > 0 {
		grants[fzScoped].Actor.Kind = api.DeviceToken // in a draft no deletes are held
		grants[fzScoped].Prefix = ""                  // access to one folder does not open a draft of more
	}
	r.m[fzFull], r.d[fzFull] = r.mem.Open(fzGrants[fzFull]), open(t, fzGrants[fzFull])
	if solo {
		r.m[fzFull] = r.d[fzFull]
	}
	// Two commits: see the open finding "granted-folder-made-with-its-parent".
	for i, p := range []string{fzTop, fzGrant} {
		setup := api.CommitRequest{Key: fmt.Sprintf("setup%d", i), Ops: []api.Op{{Kind: api.OpMkdir, Path: p}}}
		mres, merr := r.m[fzFull].Commit(r.ctx, setup)
		var serr error
		if !solo {
			_, serr = r.d[fzFull].Commit(r.ctx, setup)
		}
		if merr != nil || serr != nil {
			t.Fatal(merr, serr)
		}
		if err := r.absorb(-1-i, r.seq); err != nil {
			t.Fatal(err)
		}
		r.seq = mres.Seq
	}
	r.grantID = [2]string{r.ids[0], r.ids[1]}
	for _, c := range []int{fzScoped, fzReader} {
		r.m[c], r.d[c] = r.mem.Open(grants[c]), open(t, grants[c])
		if solo {
			r.m[c] = r.d[c]
		}
	}
	return r
}

func (r *fzRun) close() { r.s.Close() }

func (r *fzRun) addID(mid, sid, sym string) error {
	if have, ok := r.m2s[mid]; ok {
		if have != sid {
			return fmt.Errorf("Mem %s was store %s, now %s", mid, have, sid)
		}
		return nil
	}
	if other, ok := r.s2m[sid]; ok {
		return fmt.Errorf("store %s is both Mem %s and %s", sid, other, mid)
	}
	r.m2s[mid], r.s2m[sid] = sid, mid
	r.sym[sym], r.rsym[mid] = mid, sym
	r.ids = append(r.ids, mid)
	return nil
}

func (r *fzRun) sid(mid string) string {
	if s, ok := r.m2s[mid]; ok {
		return s
	}
	if h, ok := r.hm2s[mid]; ok {
		return h
	}
	return "ent_nope"
}

func (r *fzRun) addHash(h string) {
	if h != "" && !r.hashSeen[h] {
		r.hashSeen[h] = true
		r.hashes = append(r.hashes, h)
	}
}

// absorb learns the ids of what was committed after a seq and notes what was
// inside the grant.
func (r *fzRun) absorb(uid int, after int64) error {
	mc, err := r.changes(r.m[fzFull], after, 0)
	if err != nil {
		return err
	}
	sc, err := r.changes(r.d[fzFull], after, 0)
	if err != nil {
		return err
	}
	if len(mc.Changes) != len(sc.Changes) {
		return fmt.Errorf("changes after %d: Mem has %d, store %d\n mem %s\n store %s", after, len(mc.Changes), len(sc.Changes), r.showChanges(mc.Changes, false), r.showChanges(sc.Changes, true))
	}
	fresh := 0
	for i, c := range mc.Changes {
		if _, ok := r.m2s[c.Entry.ID]; !ok {
			if err := r.addID(c.Entry.ID, sc.Changes[i].Entry.ID, fmt.Sprintf("s%d:%d", uid, fresh)); err != nil {
				return err
			}
			fresh++
		}
		r.paths[c.Entry.Path] = true
		if c.Kind == api.OpDelete {
			r.deletedAt[fzRev{c.Entry.ID, c.Seq}] = true
		}
	}
	// A folder that moves brings files in or out without a change of their own.
	live, err := r.listAll(r.m[fzFull], api.ListOptions{Recursive: true})
	if err != nil {
		return err
	}
	for _, e := range live {
		r.note(e)
	}
	return nil
}

func (r *fzRun) note(e api.Entry) {
	k := fzRev{e.ID, e.Rev}
	if e.Kind == api.File {
		if _, ok := r.blocksAt[k]; !ok {
			if m, err := r.m[fzFull].Manifest(r.ctx, e.ID, e.Rev); err == nil {
				r.blocksAt[k] = m.Blocks
				for _, h := range m.Blocks {
					r.addHash(h)
				}
			}
		}
	}
	if names.Within(e.Path, fzGrant) {
		r.inside[k] = true
		for _, h := range r.blocksAt[k] {
			r.insideH[h] = true
		}
	}
}

func (r *fzRun) changes(d api.Drive, after int64, limit int) (api.ChangePage, error) {
	all := api.ChangePage{Changes: []api.Change{}}
	for {
		page, err := d.Changes(r.ctx, after, limit)
		if err != nil {
			return all, err
		}
		for i := 1; i < len(page.Changes); i++ {
			if limit > 0 && i >= limit && page.Changes[i].Seq != page.Changes[i-1].Seq {
				return all, fmt.Errorf("Changes page of limit %d has %d entries over several commits", limit, len(page.Changes))
			}
		}
		if n := len(all.Changes); n > 0 && len(page.Changes) > 0 && page.Changes[0].Seq <= all.Changes[n-1].Seq {
			return all, fmt.Errorf("Changes pages split or repeat commit %d", page.Changes[0].Seq)
		}
		all.Changes = append(all.Changes, page.Changes...)
		all.Next = page.Next
		if !page.More {
			return all, nil
		}
		if page.Next <= after {
			return all, fmt.Errorf("Changes does not advance past %d", after)
		}
		after = page.Next
	}
}

// concrete turns the symbols of a request into Mem ids and seqs.
func (r *fzRun) concrete(req api.CommitRequest) api.CommitRequest {
	id := func(s string) string {
		if !strings.HasPrefix(s, "s") {
			return s
		}
		if m, ok := r.sym[s]; ok {
			return m
		}
		return "ent_nope"
	}
	rev := func(v int64) int64 {
		if v >= 0 {
			return v
		}
		if s, ok := r.seqOf[int(-v-2)]; ok {
			return s
		}
		return 1
	}
	out := req
	out.Ops = slices.Clone(req.Ops)
	for i := range out.Ops {
		out.Ops[i].ID = id(out.Ops[i].ID)
		out.Ops[i].Base = rev(out.Ops[i].Base)
		out.Ops[i].RestoreRev = rev(out.Ops[i].RestoreRev)
	}
	out.Reads = nil
	for _, rd := range req.Reads {
		out.Reads = append(out.Reads, api.Read{ID: id(rd.ID), Rev: rev(rd.Rev)})
	}
	out.Undoes = nil
	for _, u := range req.Undoes {
		out.Undoes = append(out.Undoes, rev(u))
	}
	return out
}

func (r *fzRun) forStore(req api.CommitRequest) api.CommitRequest {
	out := req
	out.Ops = slices.Clone(req.Ops)
	for i := range out.Ops {
		if out.Ops[i].ID != "" {
			out.Ops[i].ID = r.sid(out.Ops[i].ID)
		}
	}
	if req.Reads != nil {
		out.Reads = slices.Clone(req.Reads)
		for i := range out.Reads {
			out.Reads[i].ID = r.sid(out.Reads[i].ID)
		}
	}
	return out
}

// entry is an entry as compared, with Mem's ids. unknown stands for an id that
// neither side has committed.
func (r *fzRun) entry(e api.Entry, fromStore bool) string {
	id := func(x string) string {
		if fromStore {
			if m, ok := r.s2m[x]; ok {
				return m
			}
			return "new"
		}
		if _, ok := r.m2s[x]; ok {
			return x
		}
		return "new"
	}
	mod := int64(0)
	if !e.ModTime.IsZero() {
		mod = e.ModTime.UnixNano()
	}
	actor := e.Actor
	return fmt.Sprintf("{%s in %s %q %q %s rev=%d size=%d cid=%.8s x=%v mod=%d by=%+v del=%v copyof=%s}",
		id(e.ID), id(e.Parent), e.Path, e.Name, e.Kind, e.Rev, e.Size, e.CID, e.Exec, mod, actor, e.Deleted, id(e.CopyOf))
}

func (r *fzRun) entries(list []api.Entry, fromStore bool) string {
	var b strings.Builder
	for _, e := range list {
		b.WriteString("\n    " + r.entry(e, fromStore))
	}
	return b.String()
}

func (r *fzRun) showChanges(list []api.Change, fromStore bool) string {
	var b strings.Builder
	for _, c := range list {
		fmt.Fprintf(&b, "\n    seq=%d %s prev=%d from=%q msg=%q undo=%v at=%d %s", c.Seq, c.Kind, c.PrevRev, c.From, c.Message, c.Undo, c.Time.UnixNano(), r.entry(c.Entry, fromStore))
	}
	return b.String()
}

func (r *fzRun) refusal(err error, fromStore bool) string {
	if err == nil {
		return "ok"
	}
	var e *api.Error
	if !errors.As(err, &e) {
		return "plain error " + err.Error()
	}
	out := fmt.Sprintf("%s op=%d", e.Code, e.Op)
	if e.Current != nil {
		current := *e.Current
		// Mem leaves the path of a deleted folder empty here; the store gives
		// where it was.
		if e.Code == api.CodeExists && current.Deleted && fzTolerate("exists-current-of-a-deleted-folder") {
			current.Path = ""
		}
		out += " current=" + r.entry(current, fromStore)
	}
	if len(e.Blocks) > 0 {
		out += fmt.Sprintf(" blocks=%v", e.Blocks)
	}
	if e.Hold != "" {
		out += " held"
	}
	return out
}

func (r *fzRun) result(res api.CommitResult, err error, fromStore bool) string {
	if err != nil {
		return r.refusal(err, fromStore)
	}
	out := fmt.Sprintf("seq=%d", res.Seq)
	for _, x := range res.Results {
		out += fmt.Sprintf("\n    %s %s", x.Outcome, r.entry(x.Entry, fromStore))
		if x.Copy != nil {
			out += " copy=" + r.entry(*x.Copy, fromStore)
		}
	}
	return out
}

func fzDiffer(what, mem, store string) error {
	if mem == store {
		return nil
	}
	return fmt.Errorf("%s differs\n  Mem:   %s\n  store: %s", what, mem, store)
}

// do runs one step on both sides and compares what they answer.
func (r *fzRun) do(step fzStep) error {
	// Not a whole minute: see the reproduction "hold-window-at-exactly-ten-minutes".
	r.clock.add(61 * time.Second)
	if err := r.enterDraft(step); err != nil {
		return err
	}
	switch step.Kind {
	case "settle":
		return r.settle(step)
	}
	caller := step.Caller
	var req api.CommitRequest
	if step.Kind == "commit" {
		req = r.concrete(step.Req)
	} else {
		done, ok := r.reqOf[step.Of]
		if !ok || r.parent != nil && step.Of < r.draftAt { // a draft does not know the keys of its drive
			return nil
		}
		caller, req = done.caller, done.req
		if step.Kind == "changed" {
			req.Message += "!"
		}
	}
	for _, data := range step.Puts {
		h := api.HashBlock(data)
		merr := r.m[caller].PutBlock(r.ctx, h, data)
		serr := merr
		if !r.solo {
			serr = r.d[caller].PutBlock(r.ctx, h, data)
		}
		if err := fzDiffer("PutBlock", r.refusal(merr, false), r.refusal(serr, true)); err != nil {
			return err
		}
		r.addHash(h)
		if caller == fzScoped && merr == nil {
			r.sent[h] = true
		}
	}
	if step.Kind == "commit" && fzTolerate("folder-delete-stale-after-ancestor") {
		req = r.freshFolderDeletes(req)
	}
	if step.Kind == "commit" {
		req = r.freshPutBases(req)
	}
	if r.draftAt > 0 {
		req.Deletes = api.GuardMeant
		req.Undoes = slices.DeleteFunc(req.Undoes, func(seq int64) bool { return seq <= r.forked })
	}
	mres, merr := r.m[caller].Commit(r.ctx, req)
	// Known difference: where the old path of deleted content was taken, the
	// store makes a conflict copy and Mem says exists. Ask for merge instead.
	// The same goes for a new file whose name differs only in case.
	for merr != nil && api.CodeOf(merr) == api.CodeExists {
		var e *api.Error
		errors.As(merr, &e)
		if e.Op >= len(req.Ops) || req.Ops[e.Op].Kind != api.OpPut || req.Ops[e.Op].OnConflict != api.Copy {
			break
		}
		req.Ops = slices.Clone(req.Ops)
		req.Ops[e.Op].OnConflict = api.Merge
		mres, merr = r.m[caller].Commit(r.ctx, req)
	}
	var sres api.CommitResult
	var serr error
	if r.solo {
		sres, serr = mres, merr
	} else {
		sres, serr = r.d[caller].Commit(r.ctx, r.forStore(req))
	}
	r.codes[fzCode(merr)]++
	r.ops += len(req.Ops)
	if step.Kind == "commit" {
		r.reqOf[step.Uid] = fzSent{caller, req}
		for _, op := range req.Ops {
			if op.Path != "" {
				r.paths[op.Path] = true
			}
			if op.To != "" {
				r.paths[op.To] = true
			}
			if op.Content != nil && len(op.Content.Inline) > 0 {
				h := api.HashBlock(op.Content.Inline)
				r.addHash(h)
				if caller == fzScoped && merr == nil {
					r.sent[h] = true
				}
			}
		}
	}
	after := r.seq
	if merr == nil && serr == nil && mres.Seq > after && step.Kind == "commit" {
		if err := r.absorb(step.Uid, after); err != nil {
			return err
		}
		r.seqOf[step.Uid] = mres.Seq
		r.seq = mres.Seq
	}
	// Mem answers held to a changed request with a held key.
	if step.Kind == "changed" && fzCode(merr) == api.CodeHeld && fzCode(serr) == api.CodeKeyReused && fzTolerate("changed-retry-of-a-held-commit") {
		return nil
	}
	if err := fzDiffer("commit answer", r.result(mres, merr, false), r.result(sres, serr, true)); err != nil {
		return err
	}
	if api.CodeOf(merr) == api.CodeHeld && merr != nil {
		var me, se *api.Error
		errors.As(merr, &me)
		errors.As(serr, &se)
		r.hm2s[me.Hold] = se.Hold
	}
	return nil
}

// freshFolderDeletes bases a folder delete on the current seq when a folder
// above the target changed after its base, where the store says stale and Mem
// does not.
func (r *fzRun) freshFolderDeletes(req api.CommitRequest) api.CommitRequest {
	req.Ops = slices.Clone(req.Ops)
	for i, op := range req.Ops {
		if op.Kind != api.OpDelete {
			continue
		}
		var e api.Entry
		var err error
		if op.ID != "" {
			e, err = r.m[fzFull].StatID(r.ctx, op.ID)
		} else {
			e, err = r.m[fzFull].Stat(r.ctx, op.Path)
		}
		for err == nil && e.Kind == api.Folder && e.Parent != api.RootID {
			if e, err = r.m[fzFull].StatID(r.ctx, e.Parent); err == nil && e.Rev > op.Base {
				req.Ops[i].Base = r.seq
				break
			}
		}
	}
	return req
}

// freshPutBases steps around two open findings about which bases can be merged
// from, by basing such a put on the current rev.
func (r *fzRun) freshPutBases(req api.CommitRequest) api.CommitRequest {
	req.Ops = slices.Clone(req.Ops)
	for i, op := range req.Ops {
		if op.Kind != api.OpPut || op.Content == nil || op.OnConflict != api.Merge && op.OnConflict != api.Copy {
			continue
		}
		var e api.Entry
		var err error
		if op.ID != "" {
			e, err = r.m[fzFull].StatID(r.ctx, op.ID)
		} else {
			e, err = r.m[fzFull].Stat(r.ctx, op.Path)
		}
		if err != nil || e.Kind != api.File || op.Base == e.Rev || op.Base == 0 {
			continue
		}
		if r.deletedAt[fzRev{e.ID, op.Base}] && fzTolerate("merge-from-the-rev-of-a-delete") {
			req.Ops[i].Base = e.Rev
			continue
		}
		old, err := r.m[fzFull].Manifest(r.ctx, e.ID, op.Base)
		if err != nil {
			continue
		}
		blocks := op.Content.Blocks
		if len(op.Content.Inline) > 0 {
			blocks = []string{api.HashBlock(op.Content.Inline)}
		}
		oneSided := old.Entry.CID == e.CID || old.Entry.CID == api.ContentID(op.Content.Size, blocks)
		if oneSided && !merge.Can(e.Name, e.Size) && fzTolerate("no-merge-of-a-one-sided-change-of-other-formats") {
			req.Ops[i].Base = e.Rev
		}
	}
	return req
}

func fzCode(err error) api.Code {
	if err == nil {
		return "ok"
	}
	return api.CodeOf(err)
}

func (r *fzRun) settle(step fzStep) error {
	mh, err := r.m[fzFull].Holds(r.ctx)
	if err != nil || len(mh) == 0 {
		return err
	}
	id := mh[step.Hold%len(mh)].ID
	mres, merr := apitest.Settle(r.ctx, r.m[fzFull], id, step.Yes)
	sres, serr := mres, merr
	if !r.solo {
		sres, serr = apitest.Settle(r.ctx, r.d[fzFull], r.hm2s[id], step.Yes)
	}
	if err := fzDiffer("SettleHold", fmt.Sprintf("%+v %s", mres, r.refusal(merr, false)), fmt.Sprintf("%+v %s", sres, r.refusal(serr, true))); err != nil {
		return err
	}
	if merr == nil {
		after := r.seq
		if err := r.absorb(step.Uid, after); err != nil {
			return err
		}
		info, err := r.m[fzFull].Info(r.ctx)
		if err != nil {
			return err
		}
		r.seq = info.Seq
		r.seqOf[step.Uid] = info.Seq
	}
	return nil
}

func (r *fzRun) listAll(d api.Drive, opt api.ListOptions) ([]api.Entry, error) {
	all := []api.Entry{}
	for pages := 0; ; pages++ {
		page, err := d.List(r.ctx, opt)
		if err != nil {
			return all, err
		}
		if len(page.Entries) > pageLimit(opt.Limit) {
			return all, fmt.Errorf("a page of %+v has %d entries", opt, len(page.Entries))
		}
		all = append(all, page.Entries...)
		if page.Cursor == "" {
			return all, nil
		}
		if pages > 2000 || page.Cursor == opt.Cursor {
			return all, fmt.Errorf("the cursor of %+v does not advance", opt)
		}
		opt.Cursor = page.Cursor
	}
}

func (r *fzRun) sameList(caller int, opt api.ListOptions) error {
	me, merr := r.listAll(r.m[caller], opt)
	se, serr := r.listAll(r.d[caller], opt)
	what := fmt.Sprintf("List(caller %d, %+v)", caller, opt)
	if opt.Deleted {
		// Entries of one path sort by id, which differs between the two.
		byPath := func(list []api.Entry, store bool) {
			slices.SortStableFunc(list, func(a, b api.Entry) int {
				x, y := a.ID, b.ID
				if store {
					x, y = r.s2m[x], r.s2m[y]
				}
				return strings.Compare(a.Path+"\x00"+x, b.Path+"\x00"+y)
			})
		}
		byPath(me, false)
		byPath(se, true)
	}
	return fzDiffer(what, r.refusal(merr, false)+r.entries(me, false), r.refusal(serr, true)+r.entries(se, true))
}

func (r *fzRun) sameGone(caller int, path string) error {
	ask := func(d api.Drive, store bool) string {
		page, err := d.List(r.ctx, api.ListOptions{Deleted: true, Gone: path})
		if err != nil {
			return r.refusal(err, store)
		}
		var lines []string
		for _, g := range page.Gone {
			lines = append(lines, fmt.Sprintf("%06d with %q by %s: %s", g.Seq, g.With, g.By.Name, r.entry(g.Entry, store)))
		}
		if !slices.IsSortedFunc(page.Gone, func(a, b api.Gone) int { return cmp.Compare(b.Seq, a.Seq) }) {
			lines = append(lines, "not in order")
		}
		slices.Sort(lines) // one commit can take away several, and their ids differ between the two
		return strings.Join(lines, "\n")
	}
	return fzDiffer(fmt.Sprintf("Gone(caller %d, %q)", caller, path), ask(r.m[caller], false), ask(r.d[caller], true))
}

// compare looks at the drive through every caller.
func (r *fzRun) compare() error {
	for c := range 3 {
		mi, merr := r.m[c].Info(r.ctx)
		si, serr := r.d[c].Info(r.ctx)
		if err := fzDiffer("Info", fmt.Sprint(mi.Seq, mi.Prefix, mi.Write, merr), fmt.Sprint(si.Seq, si.Prefix, si.Write, serr)); err != nil {
			return err
		}
		if err := r.sameList(c, api.ListOptions{Recursive: true}); err != nil {
			return err
		}
		if err := r.sameList(c, api.ListOptions{Deleted: true}); err != nil {
			return err
		}
	}
	return nil
}

func fzPick[T any](rng *rand.Rand, list []T) T {
	var zero T
	if len(list) == 0 {
		return zero
	}
	return list[rng.IntN(len(list))]
}

// deep asks both sides every kind of question.
func (r *fzRun) deep(rng *rand.Rand) error {
	paths := make([]string, 0, len(r.paths))
	for p := range r.paths {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	paths = append(paths, "", "nothing", fzTop, fzGrant, "P/G")
	folder := func() string {
		p := fzPick(rng, paths)
		if rng.IntN(2) == 0 {
			p, _ = names.Split(p)
		}
		return p
	}
	ids := append([]string{api.RootID, "ent_nope"}, r.ids...)
	for c := range 3 {
		for range 14 {
			opt := api.ListOptions{Recursive: rng.IntN(2) == 0, Folder: folder(), Limit: fzPick(rng, []int{0, 1, 2, 3, 7})}
			if rng.IntN(3) == 0 {
				opt.Glob = fzPick(rng, []string{"*", "a*", "**/a", "*.md", "p/g/**", "?", "[ab]*", "**", "[!a]*", "A"})
			}
			switch rng.IntN(5) {
			case 0:
				opt.Deleted = true
			case 1, 2:
				opt.AsOf = rng.Int64N(r.seq + 2)
			}
			if err := r.sameList(c, opt); err != nil {
				return err
			}
		}
		for _, p := range paths {
			me, merr := r.m[c].Stat(r.ctx, p)
			se, serr := r.d[c].Stat(r.ctx, p)
			if err := r.sameGone(c, p); p != "" && err != nil {
				return err
			}
			if err := fzDiffer(fmt.Sprintf("Stat(caller %d, %q)", c, p), r.refusal(merr, false)+r.entry(me, false), r.refusal(serr, true)+r.entry(se, true)); err != nil {
				return err
			}
		}
		for _, id := range ids {
			me, merr := r.m[c].StatID(r.ctx, id)
			se, serr := r.d[c].StatID(r.ctx, r.sid(id))
			if err := fzDiffer(fmt.Sprintf("StatID(caller %d, %s)", c, id), r.refusal(merr, false)+r.entry(me, false), r.refusal(serr, true)+r.entry(se, true)); err != nil {
				return err
			}
		}
		for range 60 {
			if err := r.sameManifest(c, fzPick(rng, ids), rng.Int64N(r.seq+2)); err != nil {
				return err
			}
		}
		for k := range r.blocksAt {
			if rng.IntN(6) == 0 {
				if err := r.sameManifest(c, k.id, k.rev); err != nil {
					return err
				}
			}
		}
		for range 4 {
			after, limit := rng.Int64N(r.seq+2), fzPick(rng, []int{0, 1, 2, 5})
			mc, merr := r.changes(r.m[c], after, limit)
			sc, serr := r.changes(r.d[c], after, limit)
			if c == fzScoped {
				fzMovedOut(mc.Changes, sc.Changes)
			}
			if err := fzDiffer(fmt.Sprintf("Changes(caller %d, %d, %d)", c, after, limit),
				fmt.Sprint(r.refusal(merr, false), " next=", mc.Next, r.showChanges(mc.Changes, false)),
				fmt.Sprint(r.refusal(serr, true), " next=", sc.Next, r.showChanges(sc.Changes, true))); err != nil {
				return err
			}
		}
		for range 8 {
			opt := api.HistoryOptions{Limit: fzPick(rng, []int{0, 1, 2, 5})}
			switch rng.IntN(6) {
			case 0:
				opt.Path = fzPick(rng, paths)
			case 1:
				opt.ID = fzPick(rng, ids)
			case 2:
				opt.User = fzGrants[rng.IntN(3)].Actor.User
			case 3:
				opt.Session = fzPick(rng, []string{"", "s1", "s2"})
			case 4:
				opt.Before = rng.Int64N(r.seq + 2)
			}
			mh, merr := r.history(r.m[c], opt)
			sopt := opt
			if sopt.ID != "" {
				sopt.ID = r.sid(sopt.ID)
			}
			sh, serr := r.history(r.d[c], sopt)
			if c == fzScoped {
				fzMovedOut(mh, sh)
			}
			if err := fzDiffer(fmt.Sprintf("History(caller %d, %+v)", c, opt), r.refusal(merr, false)+r.showChanges(mh, false), r.refusal(serr, true)+r.showChanges(sh, true)); err != nil {
				return err
			}
		}
		for seq := int64(0); seq <= r.seq+1; seq++ {
			if rng.IntN(3) != 0 {
				continue
			}
			mc, merr := r.m[c].CommitAt(r.ctx, seq)
			sc, serr := r.d[c].CommitAt(r.ctx, seq)
			show := func(x api.Commit, err error, store bool) string {
				var reads []api.Read
				for _, rd := range x.Reads {
					if store {
						rd.ID = r.s2m[rd.ID]
					}
					// Known difference: old revisions only if they were inside.
					if c == fzScoped && !r.inside[fzRev{rd.ID, rd.Rev}] {
						continue
					}
					if c == fzScoped && fzTolerate("moved-out-revision") {
						if _, err := r.m[c].Manifest(r.ctx, rd.ID, rd.Rev); err != nil {
							continue
						}
					}
					reads = append(reads, rd)
				}
				return fmt.Sprintf("%s seq=%d %+v %q at=%d reads=%v undoes=%v", r.refusal(err, store), x.Seq, x.Actor, x.Message, x.Time.Unix(), reads, x.Undoes)
			}
			if err := fzDiffer(fmt.Sprintf("CommitAt(caller %d, %d)", c, seq), show(mc, merr, false), show(sc, serr, true)); err != nil {
				return err
			}
		}
		if err := r.sameBlocks(rng, c); err != nil {
			return err
		}
		mh, merr := r.m[c].Holds(r.ctx)
		sh, serr := r.d[c].Holds(r.ctx)
		show := func(list []api.Hold, store bool) string {
			var out []string
			for _, h := range list {
				if !store {
					h.ID = r.hm2s[h.ID]
				}
				// Which paths a hold names first is not the same: the store
				// walks folder by folder, Mem sorts whole paths.
				paths := slices.Sorted(slices.Values(h.Paths))
				if len(paths) == api.HoldPaths {
					paths = nil
				}
				out = append(out, fmt.Sprintf("%s %+v %q files=%d %d%q commits=%d at=%d", h.ID, h.Actor, h.Message, h.Files, len(h.Paths), paths, h.Commits, h.Created.Unix()))
			}
			slices.Sort(out)
			return strings.Join(out, "; ")
		}
		if err := fzDiffer(fmt.Sprintf("Holds(caller %d)", c), r.refusal(merr, false)+show(mh, false), r.refusal(serr, true)+show(sh, true)); err != nil {
			return err
		}
	}
	return nil
}

// fzMovedOut applies the known difference for a move out of the prefix: the
// store gives an empty Parent and the old Name.
func fzMovedOut(mem, store []api.Change) {
	if len(mem) != len(store) {
		return
	}
	for i := range mem {
		if mem[i].Kind == api.OpDelete && store[i].Entry.Parent == "" && store[i].Entry.Deleted {
			_, name := names.Split(mem[i].Entry.Path)
			mem[i].Entry.Parent, mem[i].Entry.Name = "", name
		}
	}
}

func (r *fzRun) history(d api.Drive, opt api.HistoryOptions) ([]api.Change, error) {
	all := []api.Change{}
	for {
		page, err := d.History(r.ctx, opt)
		if err != nil {
			return all, err
		}
		for i := 1; i < len(page.Changes); i++ {
			if opt.Limit > 0 && i >= opt.Limit && page.Changes[i].Seq != page.Changes[i-1].Seq {
				return all, fmt.Errorf("History page over its limit: %+v", opt)
			}
		}
		all = append(all, page.Changes...)
		if !page.More {
			return all, nil
		}
		if opt.Before > 0 && page.Next >= opt.Before {
			return all, fmt.Errorf("History does not advance below %d", opt.Before)
		}
		opt.Before = page.Next
	}
}

func (r *fzRun) sameManifest(c int, id string, rev int64) error {
	mm, merr := r.m[c].Manifest(r.ctx, id, rev)
	sm, serr := r.d[c].Manifest(r.ctx, r.sid(id), rev)
	if c == fzScoped && rev != 0 {
		inside := r.inside[fzRev{id, rev}]
		if (merr == nil || api.CodeOf(merr) == api.CodeInvalid) && api.CodeOf(serr) == api.CodeNotFound && !inside {
			return nil // known difference
		}
		// A folder answers "is a folder", which shows the same leak.
		if api.CodeOf(merr) == api.CodeNotFound && (serr == nil || api.CodeOf(serr) == api.CodeInvalid) && inside && fzTolerate("moved-out-revision") {
			return nil
		}
	}
	return fzDiffer(fmt.Sprintf("Manifest(caller %d, %s, %d)", c, id, rev),
		fmt.Sprint(r.refusal(merr, false), r.entry(mm.Entry, false), mm.Blocks),
		fmt.Sprint(r.refusal(serr, true), r.entry(sm.Entry, true), sm.Blocks))
}

// heldInside reports whether the limited caller can read a version that has the
// block and was inside while it was current.
func (r *fzRun) heldInside(hash string) bool {
	for k, blocks := range r.blocksAt {
		if r.inside[k] && slices.Contains(blocks, hash) {
			if _, err := r.d[fzScoped].Manifest(r.ctx, r.sid(k.id), k.rev); err == nil {
				return true
			}
		}
	}
	return false
}

func (r *fzRun) sameBlocks(rng *rand.Rand, c int) error {
	if len(r.hashes) == 0 {
		return nil
	}
	var ask []string
	for range 12 {
		ask = append(ask, fzPick(rng, r.hashes))
	}
	ask = append(ask, api.HashBlock([]byte("never sent")))
	mm, merr := r.m[c].MissingBlocks(r.ctx, ask)
	sm, serr := r.d[c].MissingBlocks(r.ctx, ask)
	if err := fzDiffer("MissingBlocks refusal", r.refusal(merr, false), r.refusal(serr, true)); err != nil {
		return err
	}
	for _, h := range ask {
		m, s := !slices.Contains(mm, h), !slices.Contains(sm, h) // held
		offset, length := rng.Int64N(8)-1, rng.Int64N(20)-1
		read := func(d api.Drive, store bool) string {
			x, err := d.ReadBlock(r.ctx, h, offset, length)
			if err != nil {
				return r.refusal(err, store)
			}
			defer x.Close()
			data, err := io.ReadAll(x)
			return fmt.Sprintf("%d bytes %.8s %v", len(data), api.HashBlock(data), err)
		}
		if m != s && c == fzScoped {
			if m && !s && !r.heldInside(h) {
				continue // known difference
			}
			if !m && s && r.insideH[h] && fzTolerate("moved-out-revision") {
				continue
			}
		}
		if m != s && c != fzScoped && s && fzTolerate("replaced-content-block") {
			continue
		}
		if m != s {
			return fmt.Errorf("MissingBlocks(caller %d, %s): Mem says held=%v, store %v", c, h, m, s)
		}
		if a, b := read(r.m[c], false), read(r.d[c], true); a != b {
			return fzDiffer(fmt.Sprintf("ReadBlock(caller %d, %s, %d, %d)", c, h, offset, length), a, b)
		}
	}
	return nil
}

// generator of steps from what Mem holds now.
type fzGen struct {
	rng    *rand.Rand
	unique bool // names that are never used twice, for the secrecy test
	moveG  bool // let the full caller move the granted folder and its parent
	n      int
	grant  string // where the granted folder is, if it may move
}

func (g *fzGen) at() string {
	if g.grant != "" {
		return g.grant
	}
	return fzGrant
}

var fzNames = []string{"a", "A", "b", "B", "é", "é", "É", "ß", "ss", "SS", "a.md", "A.md", "n.txt", "x.bin"}

func (g *fzGen) name() string {
	if g.unique {
		g.n++
		return fmt.Sprintf("q%dq", g.n) + fzPick(g.rng, []string{"", "", ".md", ".bin"})
	}
	return fzPick(g.rng, fzNames)
}

func (g *fzGen) marker() string {
	g.n++
	return fmt.Sprintf("q%dq", g.n)
}

// view is what the generator knows about the drive.
type fzView struct {
	live, gone []api.Entry
}

func (r *fzRun) view() fzView {
	live, _ := r.listAll(r.m[fzFull], api.ListOptions{Recursive: true})
	gone, _ := r.listAll(r.m[fzFull], api.ListOptions{Deleted: true})
	return fzView{live, gone}
}

func (g *fzGen) path(v fzView, scoped bool) string {
	folders := []string{g.at(), g.at(), g.at()}
	if !scoped || g.rng.IntN(8) == 0 {
		folders = append(folders, "", "", fzTop)
	}
	for _, e := range v.live {
		if e.Kind == api.Folder && (!scoped || names.Within(e.Path, g.at()) || g.rng.IntN(20) == 0) {
			folders = append(folders, e.Path, e.Path)
		}
	}
	p := fzPick(g.rng, folders)
	// Sometimes an existing path, sometimes a new one below a folder.
	if len(v.live) > 0 && g.rng.IntN(3) == 0 {
		e := fzPick(g.rng, v.live)
		if !scoped || names.Within(e.Path, g.at()) {
			return e.Path
		}
	}
	n := 1
	if g.rng.IntN(4) == 0 {
		n += g.rng.IntN(3)
	}
	for range n {
		p = strings.TrimPrefix(p+"/"+g.name(), "/")
	}
	return p
}

func (g *fzGen) content() (api.Content, [][]byte) {
	rng := g.rng
	var text string
	switch rng.IntN(10) {
	case 0:
		text = ""
	case 1:
		text = fzPick(rng, []string{"x", "y", "bin\x00ary", "\xff\xfe"})
	default:
		lines := []string{"one", "two", "three", "four", "five", "six", "seven"}
		for range 1 + rng.IntN(2) {
			lines[rng.IntN(len(lines))] = fzPick(rng, []string{"red", "green", "blue"})
		}
		text = strings.Join(lines, "\n") + "\n"
	}
	if g.unique {
		text += g.marker() + "\n"
	}
	data := []byte(text)
	if rng.IntN(60) == 0 {
		data = append([]byte(strings.Repeat("big line\n", 8000)), data...) // goes to a file on disk
	}
	if len(data) > 0 && (rng.IntN(5) == 0 || len(data) > api.MaxInline) {
		if len(data) > api.MaxInline && rng.IntN(4) == 0 {
			data = append(data, make([]byte, api.BlockSize)...) // two blocks
		}
		c := api.Content{Size: int64(len(data))}
		var puts [][]byte
		for b := range slices.Chunk(data, api.BlockSize) {
			c.Blocks = append(c.Blocks, api.HashBlock(b))
			puts = append(puts, b)
		}
		return c, puts
	}
	return api.Content{Size: int64(len(data)), Inline: data}, nil
}

func (g *fzGen) step(r *fzRun, uid int) fzStep {
	rng := g.rng
	s := fzStep{Uid: uid, Kind: "commit", Caller: fzFull}
	switch x := rng.IntN(20); {
	case x < 8:
		s.Caller = fzScoped
	case x == 8:
		s.Caller = fzReader
	}
	holds, _ := r.m[fzFull].Holds(r.ctx)
	if len(holds) > 0 && rng.IntN(6) == 0 {
		s.Kind, s.Caller, s.Hold, s.Yes = "settle", fzFull, rng.IntN(4), rng.IntN(3) > 0
		return s
	}
	if len(r.reqOf) > 0 && rng.IntN(14) == 0 {
		var uids []int
		for u := range r.reqOf {
			uids = append(uids, u)
		}
		slices.Sort(uids)
		s.Kind, s.Of = fzPick(rng, []string{"retry", "retry", "changed"}), fzPick(rng, uids)
		return s
	}
	scoped := s.Caller == fzScoped
	if g.moveG {
		if info, err := r.d[fzScoped].Info(r.ctx); err == nil {
			g.grant = info.Prefix
		}
	}
	v := r.view()
	all := append(slices.Clone(v.live), v.gone...)
	s.Req = api.CommitRequest{Key: fmt.Sprintf("k%d", uid)}
	if rng.IntN(5) == 0 {
		s.Req.Message = fmt.Sprintf("m%d", uid)
	}
	if rng.IntN(5) == 0 {
		s.Req.Session = fzPick(rng, []string{"s1", "s2"})
	}
	if rng.IntN(3) == 0 {
		s.Req.Deletes = fzPick(rng, []api.DeleteGuard{api.GuardHold, api.GuardMeant})
	}
	symID := func(id string) string {
		if sym, ok := r.rsym[id]; ok {
			return sym
		}
		return "ent_nope"
	}
	symRev := func(rev int64) int64 {
		for u, seq := range r.seqOf {
			if seq == rev {
				return int64(-u - 2)
			}
		}
		return rev
	}
	nops := 1
	if rng.IntN(2) == 0 {
		nops += rng.IntN(6)
	}
	pick := func() (api.Entry, bool) {
		from := all
		if rng.IntN(3) > 0 {
			from = v.live
		}
		for range 8 {
			e := fzPick(rng, from)
			if e.ID == "" {
				break
			}
			if (!scoped || names.Within(e.Path, g.at()) || rng.IntN(15) == 0) && (g.moveG && !scoped || e.ID != r.grantID[0] && e.ID != r.grantID[1]) {
				return e, true
			}
		}
		if rng.IntN(5) == 0 && len(r.ids) > 2 {
			// Anything ever seen, including what is inside deleted folders.
			id := r.ids[2+rng.IntN(len(r.ids)-2)]
			return api.Entry{ID: id, Path: g.path(v, scoped), Rev: rng.Int64N(r.seq + 1)}, true
		}
		return api.Entry{}, false
	}
	base := func(e api.Entry) int64 {
		switch x := rng.IntN(20); {
		case x < 13:
			return symRev(e.Rev)
		case x < 15:
			return 0
		case x < 18 && len(r.seqOf) > 0:
			return symRev(rng.Int64N(r.seq + 1))
		case x == 18:
			return symRev(r.seq)
		}
		return r.seq + 3
	}
	// name sets how an op refers to e.
	name := func(op *api.Op, e api.Entry) {
		switch x := rng.IntN(20); {
		case x < 9:
			op.Path = e.Path
		case x < 15:
			op.ID = symID(e.ID)
		case x < 18:
			op.ID, op.Path = symID(e.ID), e.Path
		case x == 18:
			op.ID, op.Path = symID(e.ID), g.path(v, scoped)
		default:
			op.Path = strings.ToUpper(e.Path)
		}
		if op.Path == "" && op.ID == "" {
			op.Path = e.Path
		}
	}
	_, lost := r.d[fzScoped].Info(r.ctx)
	if g.moveG && (lost != nil && rng.IntN(5) > 0 || s.Caller == fzFull && rng.IntN(4) == 0) {
		s.Caller = fzFull
		s.Req.Ops, s.Req.Deletes = []api.Op{g.moveGrant(r, v)}, api.GuardMeant
		return s
	}
	// Many files at once, or a whole folder, so that deletes get held.
	if x := rng.IntN(24); !g.moveG && s.Caller != fzReader && x < 3 {
		if x == 0 {
			folder := g.at() + "/" + g.name()
			for i := range 6 + rng.IntN(4) {
				c := api.Content{Size: 1, Inline: []byte("m")}
				s.Req.Ops = append(s.Req.Ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("%s/%d", folder, i), Content: &c})
			}
			return s
		}
		var largest api.Entry
		most := 0
		for _, e := range v.live {
			if e.Kind != api.Folder || !names.Within(e.Path, g.at()) || e.Path == g.at() {
				continue
			}
			n := 0
			for _, f := range v.live {
				if f.Kind == api.File && names.Within(f.Path, e.Path) {
					n++
				}
			}
			if n > most {
				largest, most = e, n
			}
		}
		if most > 0 {
			s.Req.Ops = []api.Op{{Kind: api.OpDelete, ID: symID(largest.ID), Base: symRev(r.seq)}}
			s.Req.Deletes = fzPick(rng, []api.DeleteGuard{api.GuardDefault, api.GuardHold})
			return s
		}
	}
	for range nops {
		op := api.Op{Base: 0}
		switch x := rng.IntN(20); {
		case x < 3:
			op.OnConflict = api.Merge
		case x < 6:
			op.OnConflict = api.Copy
		case x == 6:
			op.OnConflict = api.Refuse
		case x == 7 && rng.IntN(8) == 0:
			op.OnConflict = "bogus"
		}
		kind := rng.IntN(100)
		e, have := pick()
		switch {
		case kind < 40 || !have && kind >= 48:
			op.Kind = api.OpPut
			content, puts := g.content()
			op.Content = &content
			// Sometimes leave the blocks out, but only ones nobody ever sent,
			// so that both refuse alike.
			if puts != nil && rng.IntN(20) == 0 && s.Caller == fzFull && g.unique {
				puts = nil
			}
			s.Puts = append(s.Puts, puts...)
			op.Exec = rng.IntN(10) == 0
			if rng.IntN(10) == 0 {
				when := time.Date(2020, 1, 2, 3, 4, 5, rng.IntN(1000), time.UTC)
				op.ModTime = &when
			}
			if have && e.Kind == api.File && rng.IntN(5) < 3 || have && rng.IntN(10) == 0 {
				name(&op, e)
				op.Base = base(e)
			} else {
				op.Path = g.path(v, scoped)
				if rng.IntN(12) == 0 {
					op.Base = base(api.Entry{Rev: r.seq})
				}
			}
		case kind < 48:
			op.Kind, op.Path = api.OpMkdir, g.path(v, scoped)
		case kind < 66:
			op.Kind = api.OpMove
			name(&op, e)
			op.Base = base(e)
			switch x := rng.IntN(12); {
			case x == 0:
				op.To = e.Path
			case x == 1:
				folder, n := names.Split(e.Path)
				op.To = strings.TrimPrefix(folder+"/"+strings.ToUpper(n), "/")
			case x == 2:
				op.To = e.Path + "/" + g.name()
			case x == 3:
				op.To = g.path(v, false)
			default:
				op.To = g.path(v, scoped)
			}
		case kind < 82:
			under := func(o api.Op) bool {
				return strings.HasPrefix(o.Path, e.Path+"/") || strings.HasPrefix(o.To, e.Path+"/")
			}
			if len(s.Req.Ops) > 0 && (e.Kind != api.File || slices.ContainsFunc(s.Req.Ops, under)) && fzTolerate("moved-under-a-folder-deleted-in-the-same-commit") {
				continue
			}
			op.Kind = api.OpDelete
			name(&op, e)
			op.Base = base(e)
			if e.Kind == api.Folder && rng.IntN(3) > 0 {
				op.Base = symRev(r.seq)
			}
		default:
			op.Kind = api.OpRestore
			if len(v.gone) > 0 && rng.IntN(3) > 0 {
				dead := fzPick(rng, v.gone)
				if !scoped || names.Within(dead.Path, g.at()) {
					e = dead
				}
			}
			name(&op, e)
			if e.Deleted && rng.IntN(4) > 0 {
				op.ID, op.Path = symID(e.ID), ""
			}
			op.Base = base(e)
			if rng.IntN(2) == 0 {
				var revs []int64
				for k := range r.blocksAt {
					// The scoped caller only asks for what was inside, where
					// the two agree.
					if k.id == e.ID && (!scoped || r.inside[k]) {
						revs = append(revs, k.rev)
					}
				}
				slices.Sort(revs)
				if len(revs) > 0 {
					op.RestoreRev = symRev(fzPick(rng, revs))
				}
			}
			if rng.IntN(3) == 0 {
				op.To = g.path(v, scoped)
			}
		}
		// Where the grant's own folder goes is tested separately.
		if !g.moveG && (op.Kind == api.OpDelete || op.Kind == api.OpMove) && (op.Path == fzTop || op.Path == fzGrant) {
			continue
		}
		s.Req.Ops = append(s.Req.Ops, op)
	}
	if len(s.Req.Ops) == 0 {
		s.Req.Ops = []api.Op{{Kind: api.OpMkdir, Path: g.path(v, scoped)}}
	}
	if rng.IntN(6) == 0 {
		var known []fzRev
		for k := range r.blocksAt {
			// The scoped caller reads only what it can see now and could see
			// then, where the two agree.
			now := slices.ContainsFunc(v.live, func(e api.Entry) bool { return e.ID == k.id && names.Within(e.Path, g.at()) })
			if !scoped || r.inside[k] && now {
				known = append(known, k)
			}
		}
		slices.SortFunc(known, func(a, b fzRev) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
		for range rng.IntN(4) {
			k := fzPick(rng, known)
			if k.id != "" {
				s.Req.Reads = append(s.Req.Reads, api.Read{ID: symID(k.id), Rev: symRev(k.rev)})
			}
		}
		if rng.IntN(4) == 0 {
			s.Req.Reads = append(s.Req.Reads, api.Read{ID: "ent_nope", Rev: 1})
		}
	}
	if rng.IntN(15) == 0 {
		s.Req.Undoes = []int64{symRev(1 + rng.Int64N(r.seq+1))}
	}
	return s
}

// moveGrant moves, deletes or restores the granted folder or its parent, or
// puts something else where the granted folder was.
func (g *fzGen) moveGrant(r *fzRun, v fzView) api.Op {
	id := r.grantID[g.rng.IntN(5)/4^1]
	e, err := r.d[fzFull].StatID(r.ctx, id)
	sym := r.rsym[id]
	if err != nil {
		for _, gone := range v.gone {
			if gone.ID == id {
				return api.Op{Kind: api.OpRestore, ID: sym, Base: gone.Rev}
			}
		}
		return api.Op{Kind: api.OpMkdir, Path: fzGrant}
	}
	x := g.rng.IntN(24)
	switch {
	case x == 0:
		return api.Op{Kind: api.OpDelete, ID: sym, Base: r.seq}
	case x < 6:
		// Something from elsewhere takes a place the grant has had.
		var folders []api.Entry
		for _, f := range v.live {
			if f.Kind == api.Folder && f.ID != r.grantID[0] && f.ID != r.grantID[1] {
				folders = append(folders, f)
			}
		}
		if len(folders) > 0 {
			f := fzPick(g.rng, folders)
			to := fzPick(g.rng, []string{fzGrant, fzTop, "moved/g", g.at()})
			return api.Op{Kind: api.OpMove, ID: r.rsym[f.ID], Base: f.Rev, To: to}
		}
	}
	to := fzPick(g.rng, []string{fzGrant, fzGrant, g.name(), "p/" + g.name(), "moved/g", "moved/" + g.name(), fzTop})
	return api.Op{Kind: api.OpMove, ID: sym, Base: e.Rev, To: to}
}

// replay runs steps on fresh drives and returns the first difference.
func fzReplay(t *testing.T, steps []fzStep, seed uint64, draftAt int) (failed int, err error) {
	dir, err := os.MkdirTemp("", "fz")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	r := fzNewRun(t, dir, false, draftAt)
	defer r.close()
	rng := rand.New(rand.NewPCG(seed, 2))
	for i, step := range steps {
		if err := r.do(step); err != nil {
			return i, err
		}
		if err := r.compare(); err != nil {
			return i, err
		}
		if i%7 == 6 || i == len(steps)-1 {
			if err := r.deep(rng); err != nil {
				return i, err
			}
		}
	}
	return len(steps), fzCheck(r.s)
}

// fzClass is what a failure is about, so that shrinking keeps to it.
func fzClass(err error) string {
	what, _, _ := strings.Cut(err.Error(), "(")
	what, _, _ = strings.Cut(what, "\n")
	return what
}

// fzShrink drops commits, then ops, while the run still fails. After a replay
// only the failing step matters, so deep questions are asked after every step
// of the last attempts.
func fzShrink(t *testing.T, steps []fzStep, seed uint64, draftAt int) ([]fzStep, error) {
	deadline := time.Now().Add(90 * time.Second)
	_, last := fzReplay(t, steps, seed, draftAt)
	if last == nil {
		return steps, errors.New("does not fail again on a second run")
	}
	want := fzClass(last)
	try := func(candidate []fzStep) bool {
		if time.Now().After(deadline) {
			return false
		}
		at, err := fzReplay(t, candidate, seed, draftAt)
		if err == nil || fzClass(err) != want {
			return false
		}
		steps, last = candidate[:min(at+1, len(candidate))], err
		return true
	}
	for size := len(steps) / 2; size > 0; size /= 2 {
		for i := len(steps) - size - 1; i >= 0; i-- {
			if i+size <= len(steps) {
				try(slices.Concat(steps[:i], steps[i+size:]))
			}
		}
	}
	for i := len(steps) - 1; i >= 0; i-- {
		for j := 0; i < len(steps) && j < len(steps[i].Req.Ops) && len(steps[i].Req.Ops) > 1; {
			c := slices.Clone(steps)
			c[i].Req.Ops = slices.Delete(slices.Clone(c[i].Req.Ops), j, j+1)
			if !try(c) {
				j++
			}
		}
	}
	return steps, last
}

// fzSeeds calls run with fixed seeds, or with seeds until BONITO_FUZZ is over.
func fzSeeds(t *testing.T, short int, run func(seed uint64) bool) {
	first := uint64(1)
	fmt.Sscan(os.Getenv("BONITO_SEED"), &first)
	var until time.Time
	if v := os.Getenv("BONITO_FUZZ"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatalf("BONITO_FUZZ: %v", err)
		}
		until = time.Now().Add(d)
	}
	for seed := first; ; seed++ {
		if until.IsZero() && seed >= first+uint64(short) || !until.IsZero() && time.Now().After(until) {
			return
		}
		if !run(seed) {
			return
		}
	}
}

func TestFuzzAgainstMem(t *testing.T) { fzAgainstMem(t, 5, func(uint64) int { return 0 }) }

// A draft answers everything as a copy of the drive would that nobody else changes.
func TestFuzzDraftAgainstMem(t *testing.T) {
	fzAgainstMem(t, 2, func(seed uint64) int { return 1 + int(seed*17%60) })
}

func fzAgainstMem(t *testing.T, short int, draft func(seed uint64) int) {
	t.Parallel()
	seeds, commits, ops, codes := 0, 0, 0, map[string]int{}
	fzSeeds(t, short, func(seed uint64) bool {
		rng := rand.New(rand.NewPCG(seed, 1))
		deep := rand.New(rand.NewPCG(seed, 2))
		draftAt := draft(seed)
		r := fzNewRun(t, t.TempDir(), false, draftAt)
		defer r.close()
		g := &fzGen{rng: rng}
		var steps []fzStep
		for uid := range 90 {
			step := g.step(r, uid)
			steps = append(steps, step)
			err := r.do(step)
			if err == nil {
				err = r.compare()
			}
			if err == nil && (uid%7 == 6 || uid == 89) {
				err = r.deep(deep)
			}
			if err == nil && uid == 89 {
				err = fzCheck(r.s)
			}
			if err != nil {
				small, smallErr := fzShrink(t, steps, seed, draftAt)
				var list strings.Builder
				for _, s := range small {
					list.WriteString("\n  " + s.String())
				}
				t.Errorf("seed %d, step %d: %v\n\nshrunk to %d steps (s<step>:<n> is the n-th entry a step made, rev -k-2 is the seq of step k):%s\n\nthat fails with: %v",
					seed, uid, err, len(small), list.String(), smallErr)
				return false
			}
			commits++
		}
		seeds++
		ops += r.ops
		sres, _ := r.d[fzFull].Holds(r.ctx)
		codes["seq"] += int(r.seq)
		codes["holds left"] += len(sres)
		for code, n := range r.codes {
			codes[string(code)] += n
		}
		return true
	})
	t.Logf("%d seeds, %d steps, %d ops, %v", seeds, commits, ops, codes)
}

// fzCheck reads the tables and checks what must always be true of them.
func fzCheck(s *Store) error {
	// s.read hides what an error that is not a refusal says.
	var bad []string
	if err := s.read(context.Background(), func(q *conn) error {
		report := func(format string, args ...any) { bad = append(bad, fmt.Sprintf(format, args...)) }
		var integrity string
		if _, err := q.get("PRAGMA integrity_check", nil, &integrity); err != nil {
			return err
		}
		if integrity != "ok" {
			report("integrity_check: %s", integrity)
		}
		type key struct {
			drive int64
			id    string
		}
		type row struct {
			seq, n, until      int64
			parent, name, fold string
			kind               api.Kind
			size               int64
			cid                []byte
			deleted            bool
		}
		versions := map[key][]row{}
		if err := q.each(`SELECT drive, id, seq, n, until, parent, name, fold, kind, size, cid, deleted FROM changes ORDER BY drive, id, seq, n`, nil, func(rows *sql.Rows) (bool, error) {
			var k key
			var v row
			err := rows.Scan(&k.drive, &k.id, &v.seq, &v.n, &v.until, &v.parent, &v.name, &v.fold, &v.kind, &v.size, &v.cid, &v.deleted)
			versions[k] = append(versions[k], v)
			return true, err
		}); err != nil {
			return err
		}
		forks := map[int64]fork{}
		if err := q.each(`SELECT n, parent, seq FROM drafts`, nil, func(rows *sql.Rows) (bool, error) {
			var n int64
			var f fork
			err := rows.Scan(&n, &f.parent, &f.seq)
			forks[n] = f
			return true, err
		}); err != nil {
			return err
		}
		uses := map[string]bool{}
		if err := q.each(`SELECT b.hash, u.drive, u.id FROM uses u JOIN blocks b ON b.n = u.block`, nil, func(rows *sql.Rows) (bool, error) {
			var h []byte
			var d int64
			var id string
			err := rows.Scan(&h, &d, &id)
			uses[fmt.Sprintf("%x %d %s", h, d, id)] = true
			return true, err
		}); err != nil {
			return err
		}
		contents := map[string][]byte{}
		sizes := map[string]int64{}
		if err := q.each(`SELECT cid, size, blocks FROM contents`, nil, func(rows *sql.Rows) (bool, error) {
			var cid, list []byte
			var size int64
			err := rows.Scan(&cid, &size, &list)
			contents[string(cid)], sizes[string(cid)] = list, size
			return true, err
		}); err != nil {
			return err
		}
		blocks := map[string]int64{}
		if err := q.each(`SELECT hash, size FROM blocks`, nil, func(rows *sql.Rows) (bool, error) {
			var h []byte
			var size int64
			err := rows.Scan(&h, &size)
			blocks[string(h)] = size
			return true, err
		}); err != nil {
			return err
		}
		checked := map[string]bool{}
		block := func(h []byte) error {
			if checked[string(h)] {
				return nil
			}
			checked[string(h)] = true
			size, ok := blocks[string(h)]
			if !ok {
				report("block %x is not in blocks", h)
				return nil
			}
			var data []byte
			found, err := q.get(smallBlock, []any{h}, &data)
			if err != nil {
				return err
			}
			if !found {
				name := hex.EncodeToString(h)
				data, err = os.ReadFile(filepath.Join(s.dir, "blocks", name[:2], name))
				if err != nil {
					report("block %x is neither in small nor on disk: %v", h, err)
					return nil
				}
			}
			sum := sha256.Sum256(data)
			if string(sum[:]) != string(h) || int64(len(data)) != size {
				report("block %x has %d bytes of %d, hash %x", h, len(data), size, sum)
			}
			return nil
		}
		current := map[key]row{}
		for k, list := range versions {
			for i, v := range list {
				next := int64(forever)
				if i+1 < len(list) {
					next = list[i+1].seq
				}
				if v.until != next {
					report("%s: version at %d.%d lasts until %d, the next starts at %d", k.id, v.seq, v.n, v.until, next)
				}
				if v.fold != names.Fold(v.name) {
					report("%s: fold of %q is %q", k.id, v.name, v.fold)
				}
				if v.kind == api.File {
					cid := hex.EncodeToString(v.cid)
					blist, ok := contents[string(v.cid)]
					switch {
					case !ok && v.size > api.BlockSize:
						report("%s at %d: no contents row for %s", k.id, v.seq, cid)
						continue
					case !ok && v.size > 0:
						blist = v.cid
					}
					if ok && sizes[string(v.cid)] != v.size {
						report("%s at %d: size %d, contents says %d", k.id, v.seq, v.size, sizes[string(v.cid)])
					}
					var hashes []string
					var total int64
					for h := range slices.Chunk(blist, sha256.Size) {
						hashes = append(hashes, hex.EncodeToString(h))
						total += blocks[string(h)]
						if err := block(h); err != nil {
							return err
						}
						if !uses[fmt.Sprintf("%x %d %s", h, k.drive, k.id)] && !uses[fmt.Sprintf("%x %d %s", h, forks[k.drive].parent, k.id)] {
							report("uses has no (%x, %d, %s) for the version at %d", h, k.drive, k.id, v.seq)
						}
					}
					if total != v.size || api.ContentID(v.size, hashes) != cid {
						report("%s at %d: content does not add up", k.id, v.seq)
					}
				}
			}
			current[k] = list[len(list)-1]
		}
		for n, f := range forks {
			for k, list := range versions {
				own := key{n, k.id}
				if _, ok := current[own]; ok || k.drive != f.parent {
					continue
				}
				for _, v := range list {
					if v.seq <= f.seq {
						current[own] = v
					}
				}
			}
		}
		taken := map[string]string{}
		for k, v := range current {
			if v.deleted {
				continue
			}
			sibling := fmt.Sprint(k.drive, " ", v.parent, " ", names.Fold(v.name))
			if other, ok := taken[sibling]; ok {
				report("%s and %s are live siblings named %q", other, k.id, v.name)
			}
			taken[sibling] = k.id
			at := v.parent
			for steps := 0; at != api.RootID; steps++ {
				p, ok := current[key{k.drive, at}]
				if !ok || p.kind != api.Folder {
					report("%s: parent %s is missing or not a folder", k.id, at)
					break
				}
				if steps > len(current) {
					report("%s: its parents form a cycle", k.id)
					break
				}
				at = p.parent
			}
		}
		var gaps int
		if _, err := q.get(`SELECT COUNT(*) FROM (SELECT d.n, d.seq, COALESCE(f.seq, 0) began FROM drives d LEFT JOIN drafts f ON f.n = d.n) d
			WHERE d.seq <> d.began + (SELECT COUNT(*) FROM commits WHERE drive = d.n) OR d.seq <> (SELECT COALESCE(MAX(seq), d.began) FROM commits WHERE drive = d.n)`, nil, &gaps); err != nil {
			return err
		}
		if gaps != 0 {
			report("commit seqs have gaps")
		}
		var lonely int
		if _, err := q.get(`SELECT COUNT(*) FROM commits k WHERE NOT EXISTS (SELECT 1 FROM changes c WHERE c.drive = k.drive AND c.seq = k.seq)`, nil, &lonely); err != nil {
			return err
		}
		if lonely != 0 {
			report("%d commits have no changes", lonely)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("cannot check the tables: %w", err)
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return fmt.Errorf("invariants broken:\n  %s", strings.Join(bad[:min(len(bad), 20)], "\n  "))
	}
	return nil
}

// fzAllowed is everything that ever was inside the folder, and where it was:
// what a caller limited to the folder may learn.
type fzAllowed struct {
	ids, paths, names, hashes map[string]bool
	everyID, everyPath        []string
	everyHash                 []string
	everyVersion              []fzRev
	text                      string // the content of those files
}

func (r *fzRun) allowed() (*fzAllowed, error) {
	a := &fzAllowed{ids: map[string]bool{"": true, api.RootID: true}, paths: map[string]bool{"": true}, names: map[string]bool{"": true}, hashes: map[string]bool{"": true}}
	type row struct {
		id, parent, name, cid string
	}
	var rows []row
	blocks := map[string][]string{}
	err := r.s.read(r.ctx, func(q *conn) error {
		return q.each(`SELECT id, parent, name, cid FROM changes ORDER BY drive, seq, n`, nil, func(x *sql.Rows) (bool, error) {
			var v row
			var cid []byte
			err := x.Scan(&v.id, &v.parent, &v.name, &cid)
			v.cid = hex.EncodeToString(cid)
			rows = append(rows, v)
			return true, err
		})
	})
	if err != nil {
		return nil, err
	}
	folder := r.sid(r.grantID[1])
	state := map[string]row{}
	everyID, everyPath, everyHash := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, v := range rows {
		if _, ok := blocks[v.cid]; !ok && v.cid != "" {
			if err := r.s.read(r.ctx, func(q *conn) error {
				list, err := q.blocksOf(v.cid)
				blocks[v.cid] = list
				return err
			}); err != nil {
				return nil, err
			}
		}
		state[v.id] = v
		everyID[v.id] = true
		if v.cid != "" {
			a.everyVersion = append(a.everyVersion, fzRev{v.id, 0})
			everyHash[v.cid] = true
			for _, h := range blocks[v.cid] {
				everyHash[h] = true
			}
		}
		for id := range state {
			var parts []string
			inside := false
			for at := id; at != api.RootID; at = state[at].parent {
				parts = append(parts, state[at].name)
				inside = inside || at == folder
			}
			slices.Reverse(parts)
			path := strings.Join(parts, "/")
			everyPath[path] = true
			if !inside {
				continue
			}
			n := state[id]
			a.ids[id], a.ids[n.parent], a.paths[path], a.names[n.name], a.hashes[n.cid] = true, true, true, true, true
			for _, h := range blocks[n.cid] {
				a.hashes[h] = true
			}
		}
		// The folder itself and what is above it show in its path.
		for at := folder; at != api.RootID; at = state[at].parent {
			n, ok := state[at]
			if !ok {
				break
			}
			a.ids[at], a.names[n.name] = true, true
			var parts []string
			for up := at; up != api.RootID; up = state[up].parent {
				parts = append(parts, state[up].name)
			}
			slices.Reverse(parts)
			a.paths[strings.Join(parts, "/")] = true
		}
	}
	for id := range everyID {
		a.everyID = append(a.everyID, id)
	}
	for p := range everyPath {
		a.everyPath = append(a.everyPath, p)
	}
	for h := range everyHash {
		a.everyHash = append(a.everyHash, h)
	}
	err = r.s.read(r.ctx, func(q *conn) error {
		for h := range a.hashes {
			var size int64
			if ok, err := q.get(`SELECT size FROM blocks WHERE hash = ?`, []any{raw(h)}, &size); err != nil || !ok || h == "" {
				continue
			}
			if data, err := r.s.block(r.ctx, q, h); err == nil {
				a.text += string(data) + " "
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(a.everyID)
	slices.Sort(a.everyPath)
	slices.Sort(a.everyHash)
	slices.SortFunc(a.everyVersion, func(x, y fzRev) int { return strings.Compare(x.id, y.id) })
	a.everyVersion = slices.Compact(a.everyVersion)
	return a, nil
}

var fzSecret = regexp.MustCompile(`q[0-9]+q|ent_[a-z2-7]{16}|[0-9a-f]{64}`)

// leaks collects what a caller was told that it should not know, by where.
type fzLeaks struct {
	a     *fzAllowed
	found map[string]string // "method field" to an example
	calls int
}

func (l *fzLeaks) add(where, format string, args ...any) {
	if _, ok := l.found[where]; !ok {
		l.found[where] = fmt.Sprintf(format, args...)
	}
}

func (l *fzLeaks) text(method, asked, got string) {
	for _, token := range fzSecret.FindAllString(got, -1) {
		if strings.Contains(asked, token) || l.a.ids[token] || l.a.hashes[token] {
			continue
		}
		known := token[0] == 'q' && strings.Contains(l.a.text, token)
		for p := range l.a.paths {
			if token[0] == 'q' && strings.Contains(p, token) {
				known = true
				break
			}
		}
		if !known {
			l.add(method+" message", "asked %q, told %q", asked, got)
		}
	}
}

func (l *fzLeaks) entry(method, asked string, e api.Entry) {
	for field, v := range map[string]struct {
		set   map[string]bool
		value string
	}{
		"id": {l.a.ids, e.ID}, "parent": {l.a.ids, e.Parent}, "copy_of": {l.a.ids, e.CopyOf},
		"path": {l.a.paths, e.Path}, "name": {l.a.names, e.Name}, "cid": {l.a.hashes, e.CID},
	} {
		if !v.set[v.value] && !(field == "path" && v.value == asked) {
			l.add(method+" "+field, "asked %q, %s %q of entry %s rev %d", asked, field, v.value, e.ID, e.Rev)
		}
	}
}

func (l *fzLeaks) err(method, asked string, err error) bool {
	l.calls++
	var e *api.Error
	if !errors.As(err, &e) {
		if err != nil {
			l.add(method+" plain-error", "%v", err)
		}
		return err != nil
	}
	if e.Code == api.CodeInternal {
		l.add(method+" internal", "asked %q: %v", asked, e)
	}
	l.text(method, asked, e.Message+" "+strings.Join(e.Blocks, " "))
	if e.Current != nil {
		l.entry(method+" current", asked, *e.Current)
	}
	return true
}

func (l *fzLeaks) changes(method, asked string, page api.ChangePage) {
	for _, c := range page.Changes {
		l.entry(method, asked, c.Entry)
		if !l.a.paths[c.From] {
			l.add(method+" from", "asked %q, from %q", asked, c.From)
		}
		l.text(method, asked, c.Message)
	}
}

// dead returns the entries that are deleted or inside something deleted, and
// the blocks they ever had.
func (r *fzRun) dead() (ids, hashes map[string]bool) {
	ids, hashes = map[string]bool{}, map[string]bool{}
	live, _ := r.listAll(r.d[fzFull], api.ListOptions{Recursive: true})
	alive := map[string]bool{}
	for _, e := range live {
		alive[e.ID] = true
	}
	for _, id := range r.ids {
		if !alive[id] {
			ids[id] = true
		}
	}
	for k, blocks := range r.blocksAt {
		if ids[k.id] {
			for _, h := range blocks {
				hashes[h] = true
			}
		}
	}
	return ids, hashes
}

// probe asks the scoped caller's drive everything.
func (r *fzRun) probe(rng *rand.Rand, l *fzLeaks) {
	d, ctx, a := r.d[fzScoped], r.ctx, l.a
	info, err := d.Info(ctx)
	if l.err("Info", "", err) {
		return
	}
	if !a.paths[info.Prefix] {
		l.add("Info prefix", "%q", info.Prefix)
	}
	// The open findings are about an as_of before the folder moved, about old
	// revisions of what is not inside now, and about what was deleted where the
	// folder is now. They are left out here unless strict.
	gone, goneHashes := r.dead()
	insideNow := map[string]bool{}
	now, _ := r.listAll(r.d[fzFull], api.ListOptions{Recursive: true})
	for _, e := range now {
		insideNow[e.ID] = names.Within(e.Path, info.Prefix)
	}
	movedSince := map[int64]bool{}
	for seq := int64(1); seq <= info.Seq; seq++ {
		then, _ := r.listAll(r.d[fzFull], api.ListOptions{Recursive: true, AsOf: seq})
		at := slices.IndexFunc(then, func(e api.Entry) bool { return e.ID == r.sid(r.grantID[1]) })
		movedSince[seq] = at < 0 || then[at].Path != info.Prefix
	}
	list := func(method string, opt api.ListOptions) {
		if opt.AsOf > 0 && movedSince[opt.AsOf] && fzTolerate("as-of-before-the-folder-moved") {
			return
		}
		for range 50 {
			page, err := d.List(ctx, opt)
			asked := fmt.Sprintf("%+v", opt)
			if l.err(method, asked, err) {
				return
			}
			for _, e := range page.Entries {
				l.entry(method, asked, e)
			}
			if page.Cursor == "" {
				return
			}
			opt.Cursor = page.Cursor
		}
	}
	list("List", api.ListOptions{Recursive: true})
	list("List", api.ListOptions{})
	list("List deleted", api.ListOptions{Deleted: true})
	for seq := int64(1); seq <= info.Seq; seq++ {
		list("List as_of", api.ListOptions{Recursive: true, AsOf: seq, Limit: 1 + rng.IntN(5)})
		list("List as_of", api.ListOptions{Recursive: true, AsOf: seq})
	}
	for _, p := range a.everyPath {
		e, err := d.Stat(ctx, p)
		if !l.err("Stat", p, err) {
			l.entry("Stat", p, e)
		}
		if rng.IntN(4) == 0 {
			list("List folder", api.ListOptions{Folder: p, Recursive: rng.IntN(2) == 0, AsOf: rng.Int64N(info.Seq + 1)})
			page, err := d.History(ctx, api.HistoryOptions{Path: p})
			if !l.err("History path", p, err) {
				l.changes("History path", p, page)
			}
		}
	}
	for _, id := range a.everyID {
		e, err := d.StatID(ctx, id)
		if !l.err("StatID", id, err) {
			l.entry("StatID", id, e)
		}
		page, err := d.History(ctx, api.HistoryOptions{ID: id})
		if !l.err("History id", id, err) {
			l.changes("History id", id, page)
		}
		for rev := range info.Seq + 1 {
			if rev > 0 && rng.IntN(3) != 0 || !insideNow[id] && fzTolerate("old-revision-of-what-is-not-inside") {
				continue
			}
			m, err := d.Manifest(ctx, id, rev)
			asked := fmt.Sprintf("%s rev %d", id, rev)
			if !l.err("Manifest", asked, err) {
				l.entry("Manifest", asked, m.Entry)
				for _, h := range m.Blocks {
					if !a.hashes[h] {
						l.add("Manifest block", "%s: %s", asked, h)
					}
				}
			}
		}
	}
	for _, h := range a.everyHash {
		if goneHashes[h] && fzTolerate("deleted-where-the-folder-is-now") {
			continue
		}
		missing, err := d.MissingBlocks(ctx, []string{h})
		if !l.err("MissingBlocks", h, err) && len(missing) == 0 && !a.hashes[h] && !r.sent[h] {
			l.add("MissingBlocks held", "%s", h)
		}
		x, err := d.ReadBlock(ctx, h, 0, -1)
		if !l.err("ReadBlock", h, err) {
			x.Close()
			if !a.hashes[h] && !r.sent[h] {
				l.add("ReadBlock data", "%s", h)
			}
		}
	}
	for seq := int64(0); seq <= info.Seq; seq++ {
		page, err := d.Changes(ctx, seq, 1+rng.IntN(4))
		if !l.err("Changes", fmt.Sprint(seq), err) {
			l.changes("Changes", fmt.Sprint(seq), page)
		}
		c, err := d.CommitAt(ctx, seq)
		if !l.err("CommitAt", fmt.Sprint(seq), err) {
			for _, rd := range c.Reads {
				if !a.ids[rd.ID] && (insideNow[rd.ID] || !fzTolerate("old-revision-of-what-is-not-inside")) {
					l.add("CommitAt reads", "seq %d: %+v", seq, rd)
				}
			}
		}
	}
	for _, opt := range []api.HistoryOptions{{}, {User: "usr_ada"}, {Session: "s1"}, {Limit: 1}} {
		page, err := d.History(ctx, opt)
		if !l.err("History", fmt.Sprintf("%+v", opt), err) {
			l.changes("History", "", page)
		}
	}
	holds, err := d.Holds(ctx)
	if !l.err("Holds", "", err) {
		for _, h := range holds {
			for _, p := range h.Paths {
				if !a.paths[p] {
					l.add("Holds path", "%q", p)
				}
			}
			if h.Actor.User != fzGrants[fzScoped].Actor.User {
				l.add("Holds actor", "%+v", h.Actor)
			}
		}
	}
	for _, opt := range []api.GrepOptions{{Pattern: "q[0-9]"}, {Pattern: "o", Context: 3}, {Pattern: "q", Folder: fzTop}} {
		page, err := d.Grep(ctx, opt)
		asked := fmt.Sprintf("%+v", opt)
		if !l.err("Grep", asked, err) {
			for _, m := range page.Matches {
				l.entry("Grep", asked, api.Entry{ID: m.ID, Path: m.Path})
				l.text("Grep", asked, strings.Join(append(append(m.Before, m.Text), m.After...), " "))
			}
		}
	}
	// Commits that cannot succeed, so that only what they say matters.
	never := api.Op{Kind: "never"}
	try := func(asked string, op api.Op) {
		r.ops++
		_, err := d.Commit(ctx, api.CommitRequest{Key: fmt.Sprintf("probe%d", r.ops), Ops: []api.Op{op, never}})
		method := "Commit " + string(op.Kind)
		l.err(method, asked, err)
		var e *api.Error
		if errors.As(err, &e) && e.Op == 1 && op.ID != "" && !a.ids[op.ID] {
			l.add(method+" accepted", "an op on the outside entry %s: %+v", op.ID, op)
		}
	}
	text := &api.Content{Size: 1, Inline: []byte("z")}
	for _, p := range a.everyPath {
		if p == "" || rng.IntN(3) != 0 {
			continue
		}
		for _, op := range []api.Op{
			{Kind: api.OpPut, Path: p, Content: text}, {Kind: api.OpPut, Path: p, Content: text, Base: 1}, {Kind: api.OpMkdir, Path: p},
			{Kind: api.OpPut, Path: p + "/z", Content: text}, {Kind: api.OpMove, Path: p, To: info.Prefix + "/z"}, {Kind: api.OpDelete, Path: p},
		} {
			try(p, op)
		}
	}
	for _, id := range a.everyID {
		if rng.IntN(2) == 0 || gone[id] && fzTolerate("deleted-where-the-folder-is-now") {
			continue
		}
		for _, op := range []api.Op{
			{Kind: api.OpPut, ID: id, Content: text}, {Kind: api.OpDelete, ID: id}, {Kind: api.OpRestore, ID: id},
			{Kind: api.OpMove, ID: id, To: info.Prefix + "/z"}, {Kind: api.OpPut, ID: id, Path: info.Prefix + "/z", Content: text},
		} {
			try(id+" "+op.Path+" "+op.To, op)
		}
	}
}

func TestFuzzFolderSecrecy(t *testing.T) {
	t.Parallel()
	calls, seeds, steps := 0, 0, 0
	found := map[string]string{}
	fzSeeds(t, 4, func(seed uint64) bool {
		rng := rand.New(rand.NewPCG(seed, 3))
		r := fzNewRun(t, t.TempDir(), true, 0)
		defer r.close()
		g := &fzGen{rng: rng, unique: true, moveG: true}
		for uid := range 70 {
			if err := r.do(g.step(r, uid)); err != nil {
				t.Errorf("seed %d step %d: %v", seed, uid, err)
				return false
			}
			steps++
			if uid%23 == 22 || uid == 69 {
				a, err := r.allowed()
				if err != nil {
					t.Fatal(err)
				}
				l := &fzLeaks{a: a, found: map[string]string{}}
				r.probe(rng, l)
				calls += l.calls
				for where, example := range l.found {
					if _, ok := found[where]; !ok {
						found[where] = fmt.Sprintf("seed %d step %d: %s", seed, uid, example)
					}
				}
			}
		}
		if err := fzCheck(r.s); err != nil {
			t.Errorf("seed %d: %v", seed, err)
		}
		seeds++
		return true
	})
	var where []string
	for w := range found {
		where = append(where, w)
	}
	slices.Sort(where)
	for _, w := range where {
		t.Errorf("leak: %s: %s", w, found[w])
	}
	t.Logf("%d seeds, %d steps, %d calls as the limited caller", seeds, steps, calls)
}

// TestFuzzFollowsMovedFolder replays the limited caller's Changes while its
// folder and the folders above it move, by the rules on api.Change, and compares
// that with what it lists.
func TestFuzzFollowsMovedFolder(t *testing.T) {
	t.Parallel()
	seeds, commits := 0, 0
	fzSeeds(t, 6, func(seed uint64) bool {
		rng := rand.New(rand.NewPCG(seed, 4))
		r := fzNewRun(t, t.TempDir(), true, 0)
		defer r.close()
		g := &fzGen{rng: rng, moveG: true}
		d := r.d[fzScoped]
		replica := map[string]api.Entry{}
		after, lost := int64(0), true
		var trail []string
		for uid := range 80 {
			step := g.step(r, uid)
			// One op a commit: listing a restored folder shows it as the commit left it.
			step.Req.Ops = step.Req.Ops[:min(1, len(step.Req.Ops))]
			trail = append(trail, step.String())
			if err := r.do(step); err != nil {
				t.Errorf("seed %d step %d: %v", seed, uid, err)
				return false
			}
			info, err := d.Info(r.ctx)
			if api.CodeOf(err) == api.CodeNotFound && err != nil {
				lost = true
				continue
			} else if err != nil {
				t.Fatal(err)
			}
			want, err := r.listAll(d, api.ListOptions{Recursive: true})
			if err != nil {
				t.Errorf("seed %d step %d: %v", seed, uid, err)
				return false
			}
			var shown string
			if !lost {
				page, err := r.changes(d, after, 0)
				if err != nil {
					t.Errorf("seed %d step %d: %v", seed, uid, err)
					return false
				}
				for _, c := range page.Changes {
					shown += fmt.Sprintf("\n  %s %s %q from %q", c.Kind, c.Entry.ID, c.Entry.Path, c.From)
					old := replica[c.Entry.ID].Path
					switch c.Kind {
					case api.OpDelete:
						delete(replica, c.Entry.ID)
						for id, e := range replica {
							if old != "" && strings.HasPrefix(e.Path, old+"/") {
								delete(replica, id)
							}
						}
					case api.OpMove:
						for id, e := range replica {
							if old != "" && strings.HasPrefix(e.Path, old+"/") {
								e.Path = c.Entry.Path + strings.TrimPrefix(e.Path, old)
								replica[id] = e
							}
						}
						replica[c.Entry.ID] = c.Entry
					default:
						replica[c.Entry.ID] = c.Entry
						if c.Kind == api.OpRestore && c.Entry.Kind == api.Folder {
							below, err := r.listAll(d, api.ListOptions{Folder: c.Entry.Path, Recursive: true, AsOf: c.Seq})
							if err != nil {
								shown += fmt.Sprintf("\n  cannot list %q as of %d: %v", c.Entry.Path, c.Seq, err)
							}
							for _, e := range below {
								replica[e.ID] = e
							}
						}
					}
				}
				show := func(list []api.Entry) string {
					var out []string
					for _, e := range list {
						out = append(out, fmt.Sprintf("%s %q %.8s", e.ID, e.Path, e.CID))
					}
					slices.Sort(out)
					return strings.Join(out, "\n  ")
				}
				var got []api.Entry
				for _, e := range replica {
					got = append(got, e)
				}
				if show(got) != show(want) {
					t.Errorf("seed %d step %d: replaying the limited caller's changes (prefix %q) gives\n  %s\nbut it lists\n  %s\nlast changes:%s\nlast steps:\n %s",
						seed, uid, info.Prefix, show(got), show(want), shown, strings.Join(trail[max(0, len(trail)-4):], "\n "))
					return false
				}
				commits++
			}
			replica = map[string]api.Entry{}
			for _, e := range want {
				replica[e.ID] = e
			}
			after, lost = info.Seq, false
		}
		seeds++
		return true
	})
	t.Logf("%d seeds, %d replays", seeds, commits)
}

// fzBoth is Mem and the store side by side for the reproductions. p/g exists,
// and the second caller is limited to it.
type fzBoth struct {
	clock *fzClock
	t     *testing.T
	m, d  [3]api.Drive
	n     int
}

func fzPair(t *testing.T) *fzBoth {
	s := fresh(t)
	mem := apitest.NewMem("test")
	clock := newClock()
	mem.SetClock(clock.now)
	s.now = clock.now
	open := suite(s)
	b := &fzBoth{t: t, clock: clock}
	b.m[fzFull], b.d[fzFull] = mem.Open(fzGrants[fzFull]), open(t, fzGrants[fzFull])
	b.both(fzFull, api.Op{Kind: api.OpMkdir, Path: fzTop})
	b.both(fzFull, api.Op{Kind: api.OpMkdir, Path: fzGrant})
	b.m[fzScoped], b.d[fzScoped] = mem.Open(fzGrants[fzScoped]), open(t, fzGrants[fzScoped])
	return b
}

type fzAnswer struct {
	res api.CommitResult
	err error
}

func (a fzAnswer) String() string {
	if a.err != nil {
		return a.err.Error()
	}
	var out []string
	for _, r := range a.res.Results {
		out = append(out, fmt.Sprintf("%s %q rev %d", r.Outcome, r.Entry.Path, r.Entry.Rev))
		if r.Copy != nil {
			out = append(out, fmt.Sprintf("copy %q", r.Copy.Path))
		}
	}
	return strings.Join(out, ", ")
}

// both commits on Mem and on the store. Ops name entries by path, or by the
// path they had when made, with "@path" as their id.
func (b *fzBoth) both(c int, ops ...api.Op) (mem, store fzAnswer) {
	b.n++
	key := fmt.Sprintf("r%d", b.n)
	mem.res, mem.err = b.m[c].Commit(b.t.Context(), api.CommitRequest{Key: key, Ops: slices.Clone(ops)})
	store.res, store.err = b.d[c].Commit(b.t.Context(), api.CommitRequest{Key: key, Ops: slices.Clone(ops)})
	return mem, store
}

// on commits on the store alone and fails the test if it is refused.
func (b *fzBoth) on(ops ...api.Op) []api.OpResult {
	b.t.Helper()
	b.n++
	res, err := b.d[fzFull].Commit(b.t.Context(), api.CommitRequest{Key: fmt.Sprintf("r%d", b.n), Ops: ops})
	if err != nil {
		b.t.Fatal(err)
	}
	return res.Results
}

func fzPut(path, content string, base int64) api.Op {
	return api.Op{Kind: api.OpPut, Path: path, Base: base, Content: &api.Content{Size: int64(len(content)), Inline: []byte(content)}}
}

// TestFuzzFindings holds the shortest op list for what the randomized tests found.
func TestFuzzFindings(t *testing.T) {
	t.Parallel()
	mv := func(from, to string, base int64) api.Op {
		return api.Op{Kind: api.OpMove, Path: from, To: to, Base: base}
	}
	run := func(name string, f func(t *testing.T, b *fzBoth)) {
		t.Run(name, func(t *testing.T) { f(t, fzPair(t)) })
	}
	run("manifest-shows-where-a-moved-out-file-is", func(t *testing.T, b *fzBoth) {
		e := b.on(fzPut("p/g/a", "1", 0))[0].Entry
		b.on(mv("p/g/a", "private/layoffs.txt", e.Rev))
		m, err := b.d[fzScoped].Manifest(t.Context(), e.ID, e.Rev)
		if api.CodeOf(err) != api.CodeNotFound || err == nil {
			t.Errorf("limited Manifest(id, %d) after the move: want not_found, got path %q, err %v", e.Rev, m.Entry.Path, err)
		}
	})
	run("as-of-lists-what-was-at-the-path-the-folder-moved-to", func(t *testing.T, b *fzBoth) {
		s := b.on(fzPut("priv/secret", "s", 0))[0].Entry
		priv, _ := b.d[fzFull].Stat(t.Context(), "priv")
		g, _ := b.d[fzFull].Stat(t.Context(), fzGrant)
		b.on(api.Op{Kind: api.OpDelete, Path: "priv", Base: s.Rev})
		b.on(mv(fzGrant, "priv", g.Rev))
		page, err := b.d[fzScoped].List(t.Context(), api.ListOptions{Recursive: true, AsOf: s.Rev})
		for _, e := range page.Entries {
			if e.ID == s.ID || e.ID == priv.ID {
				t.Errorf("limited List(as_of %d) shows %q %s cid %.8s, which never was in the folder (err %v)", s.Rev, e.Path, e.ID, e.CID, err)
			}
		}
	})
	run("deleted-elsewhere-becomes-readable-where-the-folder-is", func(t *testing.T, b *fzBoth) {
		g, _ := b.d[fzFull].Stat(t.Context(), fzGrant)
		g = b.on(mv(fzGrant, "away", g.Rev))[0].Entry
		s := b.on(fzPut("p/g/dir/secret", "s", 0))[0].Entry
		dir, _ := b.d[fzFull].Stat(t.Context(), "p/g/dir")
		old, _ := b.d[fzFull].Stat(t.Context(), fzGrant)
		b.on(api.Op{Kind: api.OpDelete, ID: old.ID, Base: s.Rev})
		b.on(mv("away", fzGrant, g.Rev))
		m, err := b.d[fzScoped].Manifest(t.Context(), s.ID, s.Rev)
		if err == nil {
			t.Errorf("limited Manifest of a file that never was in the folder: got %q blocks %d", m.Entry.Path, len(m.Blocks))
		}
		_, err = b.d[fzScoped].Commit(t.Context(), api.CommitRequest{Key: "x", Ops: []api.Op{{Kind: api.OpRestore, ID: dir.ID, Base: dir.Rev}}})
		if api.CodeOf(err) != api.CodeNotFound || err == nil {
			t.Errorf("limited restore by id of a folder that never was in the folder: want not_found, got %v", err)
		}
	})
	run("hold-window-at-exactly-ten-minutes", func(t *testing.T, b *fzBoth) {
		var put []api.Op
		for i := range 12 {
			put = append(put, fzPut(fmt.Sprintf("p/g/%d", i), "x", 0))
		}
		m, _ := b.both(fzFull, put...)
		drop := func(from, to int) []api.Op {
			var ops []api.Op
			for i := from; i < to; i++ {
				ops = append(ops, api.Op{Kind: api.OpDelete, Path: fmt.Sprintf("p/g/%d", i), Base: m.res.Seq})
			}
			return ops
		}
		b.both(fzScoped, drop(0, 3)...)
		b.clock.add(api.HoldWindow)
		a, d := b.both(fzScoped, drop(3, 6)...)
		if api.CodeOf(a.err) != api.CodeOf(d.err) || (a.err == nil) != (d.err == nil) {
			t.Errorf("12 files; agent deletes 3, then 3 more exactly 10 minutes later: Mem %v, store %v", a.err, d.err)
		}
	})
	run("changed-retry-of-a-held-commit", func(t *testing.T, b *fzBoth) {
		var put []api.Op
		for i := range 6 {
			put = append(put, fzPut(fmt.Sprintf("p/g/d/%d", i), "x", 0))
		}
		m, _ := b.both(fzFull, put...)
		req := api.CommitRequest{Key: "k", Ops: []api.Op{{Kind: api.OpDelete, Path: "p/g/d", Base: m.res.Seq}}}
		for _, message := range []string{"", "changed"} {
			req.Message = message
			_, merr := b.m[fzScoped].Commit(t.Context(), req)
			_, serr := b.d[fzScoped].Commit(t.Context(), req)
			if api.CodeOf(merr) != api.CodeOf(serr) {
				t.Errorf("held delete, then the same key with message %q: Mem %s, store %s", message, api.CodeOf(merr), api.CodeOf(serr))
			}
		}
	})
	run("trash-ignores-as-of", func(t *testing.T, b *fzBoth) {
		e := b.on(fzPut("p/g/a", "1", 0))[0].Entry
		b.on(api.Op{Kind: api.OpDelete, Path: "p/g/a", Base: e.Rev})
		opt := api.ListOptions{Deleted: true, AsOf: e.Rev}
		m, _ := b.m[fzFull].List(t.Context(), opt)
		d, _ := b.d[fzFull].List(t.Context(), opt)
		if len(m.Entries) != len(d.Entries) {
			t.Errorf("List(deleted, as_of %d): Mem %d entries, store %d", e.Rev, len(m.Entries), len(d.Entries))
		}
	})
	same := func(t *testing.T, what string, m, d fzAnswer) {
		t.Helper()
		if fmt.Sprint(m, api.CodeOf(m.err)) != fmt.Sprint(d, api.CodeOf(d.err)) {
			t.Errorf("%s\n  Mem:   %v\n  store: %v", what, m, d)
		}
	}
	run("granted-folder-made-with-its-parent", func(t *testing.T, b *fzBoth) {
		s := fresh(t)
		mem := apitest.NewMem("test")
		open := suite(s)
		for _, d := range []api.Drive{mem.Open(fzGrants[fzFull]), open(t, fzGrants[fzFull])} {
			if _, err := d.Commit(t.Context(), api.CommitRequest{Key: "1", Ops: []api.Op{{Kind: api.OpMkdir, Path: fzGrant}}}); err != nil {
				t.Fatal(err)
			}
		}
		m, _ := mem.Open(fzGrants[fzScoped]).Changes(t.Context(), 0, 0)
		d, _ := open(t, fzGrants[fzScoped]).Changes(t.Context(), 0, 0)
		if len(m.Changes) != len(d.Changes) {
			t.Errorf("limited Changes(0) after mkdir p/g: Mem %d changes, store %d (%s then %s)", len(m.Changes), len(d.Changes), d.Changes[0].Kind, d.Changes[len(d.Changes)-1].Kind)
		}
	})
	run("folder-delete-after-a-folder-above-moved", func(t *testing.T, b *fzBoth) {
		m, _ := b.both(fzFull, api.Op{Kind: api.OpMkdir, Path: "a/b"})
		seq := m.res.Seq
		b.both(fzFull, mv("a", "c", seq))
		m, d := b.both(fzFull, api.Op{Kind: api.OpDelete, Path: "c/b", Base: seq})
		same(t, "mkdir a/b; move a c; delete c/b base=<seq of mkdir>", m, d)
	})
	run("folder-delete-after-a-folder-above-was-gone", func(t *testing.T, b *fzBoth) {
		m, _ := b.both(fzFull, api.Op{Kind: api.OpMkdir, Path: "a/b"})
		seq := m.res.Seq
		dirM, _ := b.m[fzFull].Stat(t.Context(), "a")
		dirD, _ := b.d[fzFull].Stat(t.Context(), "a")
		b.both(fzFull, api.Op{Kind: api.OpDelete, Path: "a", Base: seq})
		for d, id := range map[api.Drive]string{b.m[fzFull]: dirM.ID, b.d[fzFull]: dirD.ID} {
			if _, err := d.Commit(t.Context(), api.CommitRequest{Key: "back", Ops: []api.Op{{Kind: api.OpRestore, ID: id, Base: seq + 1}}}); err != nil {
				t.Fatal(err)
			}
		}
		m, d := b.both(fzFull, api.Op{Kind: api.OpDelete, Path: "a/b", Base: seq})
		same(t, "mkdir a/b; delete a; restore a; delete a/b base=<seq of mkdir>", m, d)
		if api.CodeOf(m.err) != api.CodeStale {
			t.Errorf("got %v, want stale", m.err)
		}
	})
	run("delete-a-folder-made-in-the-same-commit", func(t *testing.T, b *fzBoth) {
		m, _ := b.both(fzFull, fzPut("a", "1", 0))
		first := m.res.Seq
		b.both(fzFull, fzPut("other", "2", 0))
		m, d := b.both(fzFull, mv("a", "new/a", first), api.Op{Kind: api.OpDelete, Path: "new", Base: first})
		same(t, "put a; put other; [move a new/a, delete new base=<seq of put a>]", m, d)
		if m.err != nil {
			t.Error(m.err)
		}
	})
	run("restore-then-delete-a-folder-in-one-commit", func(t *testing.T, b *fzBoth) {
		m, d := b.both(fzFull, fzPut("a/f", "1", 0))
		dirM, _ := b.m[fzFull].Stat(t.Context(), "a")
		dirD, _ := b.d[fzFull].Stat(t.Context(), "a")
		b.both(fzFull, api.Op{Kind: api.OpDelete, Path: "a", Base: m.res.Seq})
		deleted := m.res.Seq + 1
		ops := func(id string) []api.Op {
			return []api.Op{{Kind: api.OpRestore, ID: id, Base: deleted}, {Kind: api.OpDelete, ID: id, Base: 0}}
		}
		m.res, m.err = b.m[fzFull].Commit(t.Context(), api.CommitRequest{Key: "z", Ops: ops(dirM.ID)})
		d.res, d.err = b.d[fzFull].Commit(t.Context(), api.CommitRequest{Key: "z", Ops: ops(dirD.ID)})
		same(t, "put a/f; delete a; [restore a, delete a base=0]", m, d)
	})
	run("block-sent-inline-by-an-earlier-op", func(t *testing.T, b *fzBoth) {
		m, d := b.both(fzFull, fzPut("a", "one", 0), api.Op{Kind: api.OpPut, Path: "b", Content: &api.Content{Size: 3, Blocks: []string{api.HashBlock([]byte("one"))}}})
		same(t, `[put a inline "one", put b blocks=[hash of "one"]]`, m, d)
	})
	run("merge-from-the-rev-of-a-delete", func(t *testing.T, b *fzBoth) {
		m, _ := b.both(fzFull, fzPut("a.md", "1\n", 0))
		first := m.res.Seq
		b.both(fzFull, api.Op{Kind: api.OpDelete, Path: "a.md", Base: first})
		mt, _ := b.m[fzFull].List(t.Context(), api.ListOptions{Deleted: true})
		dt, _ := b.d[fzFull].List(t.Context(), api.ListOptions{Deleted: true})
		restore := func(d api.Drive, id string) {
			if _, err := d.Commit(t.Context(), api.CommitRequest{Key: "back", Ops: []api.Op{{Kind: api.OpRestore, ID: id, Base: first + 1}}}); err != nil {
				t.Fatal(err)
			}
		}
		restore(b.m[fzFull], mt.Entries[0].ID)
		restore(b.d[fzFull], dt.Entries[0].ID)
		op := fzPut("a.md", "2\n", first+1)
		op.OnConflict = api.Merge
		m, d := b.both(fzFull, op)
		same(t, "put a.md; delete; restore; put a.md base=<rev of the delete> merge", m, d)
	})
	run("no-merge-of-a-one-sided-change-of-other-formats", func(t *testing.T, b *fzBoth) {
		m, _ := b.both(fzFull, fzPut("x.bin", "1", 0))
		first := m.res.Seq
		b.both(fzFull, mv("x.bin", "y.bin", first))
		op := fzPut("y.bin", "2", first)
		op.OnConflict = api.Merge
		m, d := b.both(fzFull, op)
		same(t, "put x.bin; move to y.bin; put y.bin base=<first rev> merge (only the name changed since)", m, d)
	})
	run("exists-current-of-a-deleted-folder", func(t *testing.T, b *fzBoth) {
		b.both(fzFull, api.Op{Kind: api.OpMkdir, Path: "a"})
		am, _ := b.m[fzFull].Stat(t.Context(), "a")
		ad, _ := b.d[fzFull].Stat(t.Context(), "a")
		b.both(fzFull, api.Op{Kind: api.OpDelete, Path: "a", Base: am.Rev})
		put := func(d api.Drive, id string) string {
			op := fzPut("", "1", 0)
			op.ID = id
			_, err := d.Commit(t.Context(), api.CommitRequest{Key: "p", Ops: []api.Op{op}})
			var e *api.Error
			if !errors.As(err, &e) || e.Current == nil {
				return fmt.Sprint(err)
			}
			return fmt.Sprintf("%s current.path=%q", e.Code, e.Current.Path)
		}
		if m, d := put(b.m[fzFull], am.ID), put(b.d[fzFull], ad.ID); m != d {
			t.Errorf("mkdir a; delete a; put by the id of a: Mem %s, store %s", m, d)
		}
	})
	run("moved-under-a-folder-deleted-in-the-same-commit", func(t *testing.T, b *fzBoth) {
		m, _ := b.both(fzFull, fzPut("f", "1", 0), api.Op{Kind: api.OpMkdir, Path: "d"})
		seq := m.res.Seq
		fm, _ := b.m[fzFull].Stat(t.Context(), "f")
		fd, _ := b.d[fzFull].Stat(t.Context(), "f")
		b.both(fzFull, mv("f", "d/f", seq), api.Op{Kind: api.OpDelete, Path: "d", Base: seq})
		mm, _ := b.m[fzFull].Manifest(t.Context(), fm.ID, seq)
		dm, _ := b.d[fzFull].Manifest(t.Context(), fd.ID, seq)
		if mm.Entry.Path != dm.Entry.Path {
			t.Errorf("put f, mkdir d; [move f d/f, delete d]; Manifest(f, 1).path: Mem %q, store %q", mm.Entry.Path, dm.Entry.Path)
		}
	})
}

// TestFuzzConcurrent runs 16 writers and 8 readers and checks that every read
// was consistent. Run it with -race as well.
func TestFuzzConcurrent(t *testing.T) {
	t.Parallel()
	rounds, totalCommits, totalReads := 0, 0, 0
	fzSeeds(t, 1, func(seed uint64) bool {
		s := open(t, t.TempDir())
		defer s.Close()
		open := suite(s)
		full, scoped := open(t, fzGrants[fzFull]), api.Drive(nil)
		ctx := t.Context()
		if _, err := full.Commit(ctx, api.CommitRequest{Key: "g", Ops: []api.Op{{Kind: api.OpMkdir, Path: fzGrant}}}); err != nil {
			t.Fatal(err)
		}
		scoped = open(t, fzGrants[fzScoped])
		type listing struct {
			low, high int64
			asOf      bool
			entries   []api.Entry
		}
		var mu sync.Mutex
		var lists []listing
		answers := map[string]string{}
		var writers, readers sync.WaitGroup
		var stop atomic.Bool
		var made atomic.Int64
		for w := range 16 {
			writers.Go(func() {
				rng := rand.New(rand.NewPCG(seed, uint64(w)))
				g := &fzGen{rng: rng}
				d := full
				if w%5 == 4 {
					d = scoped
				}
				for i := range 40 {
					live, _ := d.List(ctx, api.ListOptions{Recursive: true})
					v := fzView{live: live.Entries}
					req := api.CommitRequest{Key: fmt.Sprintf("w%d-%d", w, i), Message: fmt.Sprintf("w%d-%d", w, i), Deletes: api.GuardMeant}
					for range 1 + rng.IntN(4) {
						e := fzPick(rng, v.live)
						content, puts := g.content()
						for _, p := range puts {
							// The writers may delete the limited caller's folder.
							if err := d.PutBlock(ctx, api.HashBlock(p), p); err != nil && api.CodeOf(err) != api.CodeNotFound {
								t.Errorf("PutBlock: %v", err)
							}
						}
						switch k := rng.IntN(10); {
						case k < 5 || e.ID == "":
							op := api.Op{Kind: api.OpPut, Path: g.path(v, d == scoped), Content: &content, OnConflict: fzPick(rng, []api.OnConflict{"", api.Merge, api.Copy})}
							if e.Kind == api.File && rng.IntN(2) == 0 {
								op.Path, op.Base = e.Path, e.Rev
							}
							req.Ops = append(req.Ops, op)
						case k < 7:
							req.Ops = append(req.Ops, api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: g.path(v, d == scoped)})
						case k < 9:
							req.Ops = append(req.Ops, api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
						default:
							req.Ops = append(req.Ops, api.Op{Kind: api.OpMkdir, Path: g.path(v, d == scoped)})
						}
					}
					// The same request twice at once must apply once and answer alike.
					var got [2]string
					var twice sync.WaitGroup
					for j := range 1 + rng.IntN(2) {
						twice.Go(func() {
							res, err := d.Commit(ctx, req)
							text, _ := json.Marshal(res)
							got[j] = string(text)
							if err != nil {
								got[j] = "refused"
								if c := api.CodeOf(err); c == api.CodeInternal || c == api.CodeUnavailable {
									t.Errorf("commit: %v", err)
								}
							}
						})
					}
					twice.Wait()
					if got[1] != "" && got[0] != got[1] && got[0] != "refused" && got[1] != "refused" {
						t.Errorf("one key, two results:\n%s\n%s", got[0], got[1])
					}
					if got[0] != "refused" {
						made.Add(1)
						mu.Lock()
						answers[req.Message] = got[0]
						mu.Unlock()
					}
				}
			})
		}
		for reader := range 8 {
			readers.Go(func() {
				rng := rand.New(rand.NewPCG(seed, uint64(100+reader)))
				seen := int64(0)
				for !stop.Load() {
					before, err := full.Info(ctx)
					if err != nil {
						t.Error(err)
						return
					}
					opt := api.ListOptions{Recursive: true}
					l := listing{low: before.Seq}
					if reader%2 == 1 && before.Seq > 0 {
						opt.AsOf, l.asOf = 1+rng.Int64N(before.Seq), true
						l.low, opt.Limit = opt.AsOf, 1+rng.IntN(9)
					}
					page, err := full.List(ctx, opt)
					for err == nil {
						l.entries = append(l.entries, page.Entries...)
						if page.Cursor == "" || !l.asOf {
							break
						}
						opt.Cursor = page.Cursor
						page, err = full.List(ctx, opt)
					}
					if err != nil || !l.asOf && page.Cursor != "" {
						if err != nil {
							t.Error(err)
						}
						return
					}
					after, _ := full.Info(ctx)
					l.high = after.Seq
					if l.asOf {
						l.high = l.low
					}
					mu.Lock()
					if len(lists) < 3000 {
						lists = append(lists, l)
					}
					mu.Unlock()
					changes, err := full.Changes(ctx, seen, 1+rng.IntN(20))
					if err != nil {
						t.Error(err)
						return
					}
					for _, c := range changes.Changes {
						if c.Seq != seen && c.Seq != seen+1 {
							t.Errorf("Changes jumps from seq %d to %d", seen, c.Seq)
						}
						seen = c.Seq
					}
					if _, err := scoped.List(ctx, api.ListOptions{Recursive: true}); err != nil && api.CodeOf(err) != api.CodeNotFound {
						t.Error(err)
					}
				}
			})
		}
		writers.Wait()
		stop.Store(true)
		readers.Wait()

		r := &fzRun{t: t, ctx: ctx}
		all, err := r.changes(full, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		// Every listing must be the replay of Changes up to one seq in its window.
		nodes := map[string]api.Entry{}
		states := []string{""}
		shape := func(list []api.Entry) string {
			var out []string
			for _, e := range list {
				out = append(out, fmt.Sprintf("%s %q %d %.8s", e.ID, e.Path, e.Rev, e.CID))
			}
			slices.Sort(out)
			return strings.Join(out, "\n")
		}
		commitOf := map[string]int64{}
		for i, c := range all.Changes {
			if have, ok := commitOf[c.Message]; ok && have != c.Seq {
				t.Errorf("commit %s is there twice, at %d and %d", c.Message, have, c.Seq)
			}
			commitOf[c.Message] = c.Seq
			nodes[c.Entry.ID] = c.Entry
			if i+1 < len(all.Changes) && all.Changes[i+1].Seq == c.Seq {
				continue
			}
			if int(c.Seq) != len(states) {
				t.Fatalf("seq %d follows %d", c.Seq, len(states)-1)
			}
			var live []api.Entry
			for _, e := range nodes {
				path, ok := e.Name, !e.Deleted
				for at := e.Parent; ok && at != api.RootID; at = nodes[at].Parent {
					path, ok = nodes[at].Name+"/"+path, !nodes[at].Deleted
				}
				if ok {
					e.Path = path
					live = append(live, e)
				}
			}
			states = append(states, shape(live))
		}
		for _, l := range lists {
			got := shape(l.entries)
			if !slices.Contains(states[l.low:l.high+1], got) {
				t.Errorf("seed %d: a listing between seq %d and %d (as_of %v) is not the replay of Changes at any of them:\n%s\nreplay at %d:\n%s", seed, l.low, l.high, l.asOf, got, l.low, states[l.low])
				break
			}
		}
		for message, answer := range answers {
			var res api.CommitResult
			if err := json.Unmarshal([]byte(answer), &res); err != nil {
				t.Fatal(err)
			}
			if seq, ok := commitOf[message]; ok && seq != res.Seq {
				t.Errorf("commit %s was told seq %d, is at %d", message, res.Seq, seq)
			}
		}
		if err := fzCheck(s); err != nil {
			t.Errorf("seed %d: %v", seed, err)
		}
		rounds, totalCommits, totalReads = rounds+1, totalCommits+int(made.Load()), totalReads+len(lists)
		return !t.Failed()
	})
	t.Logf("%d rounds, %d acknowledged commits, %d listings checked", rounds, totalCommits, totalReads)
}
