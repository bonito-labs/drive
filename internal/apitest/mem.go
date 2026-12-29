// Package apitest has a drive that lives in memory and the tests every
// implementation of api.Drive must pass.
package apitest

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/merge"
	"github.com/bonito-labs/drive/internal/names"
	"github.com/bonito-labs/drive/internal/rules"
	"github.com/bonito-labs/drive/internal/search"
)

// Mem is one drive in memory. It is correct and slow: use it in tests.
type Mem struct {
	mu       sync.Mutex
	name     string
	seq      int64
	nextID   int
	versions map[string][]node // by entry id, oldest first
	log      []record
	commits  map[int64]api.Commit
	blocks   map[string][]byte
	keys     map[commitKey]keyed
	holds    []*hold
	rules    api.Rules
	settling int64 // seq before the hold that is being applied, or 0
	// Whether a rule held it, and the seq when the commit was set aside.
	settlesRule bool
	seen        int64
	did         *commit                 // what was applied last
	kept        map[string]bool         // files that it leaves
	deletes     map[api.Actor][]deleted // recent, by who
	uncounted   map[api.Actor][]deleted // of files they had just made
	changed     chan struct{}
	now         func() time.Time
	links       []memLink
	people      map[string]bool     // who opened it
	made        map[string]madeFile // new files, by entry id
	sharedFiles map[string]int64    // first revisions claimed by multiple requests
}

type node struct {
	entry  api.Entry // Path is only right for tombstones
	blocks []string
}

type record struct {
	change        api.Change
	before, after string            // paths, empty when not there
	was           string            // the same as before, also for an op that does not say
	from, into    map[string]string // the folders it was in before and after, and where they were
	n             int               // its place in the commit
	by            int               // the op of the request that made it
}

// The memory drive identifies a token by its actor and folder grant.
type commitKey struct {
	user               string
	kind               api.TokenKind
	label, prefix, key string
}

type keyed struct {
	hash   [32]byte
	result api.CommitResult
	err    error // set when a person refused it
}

// Grant is what one caller may do.
type Grant struct {
	Actor    api.Actor
	Prefix   string
	ReadOnly bool
	Owner    bool // of the drive; other people can change files only
}

// NewMem returns an empty drive.
func NewMem(name string) *Mem {
	return &Mem{
		name: name, versions: map[string][]node{}, commits: map[int64]api.Commit{}, blocks: map[string][]byte{},
		keys: map[commitKey]keyed{}, deletes: map[api.Actor][]deleted{}, uncounted: map[api.Actor][]deleted{}, changed: make(chan struct{}), now: time.Now,
	}
}

// SetClock replaces the time source, so that seeded history can lie in the past.
func (m *Mem) SetClock(now func() time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now = now
}

// Open returns the drive as one caller sees it.
func (m *Mem) Open(g Grant) api.Drive {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.people == nil {
		m.people = map[string]bool{}
	}
	m.people[g.Actor.User] = true
	return &view{m: m, grant: g, sent: map[string]bool{}}
}

type view struct {
	m     *Mem
	grant Grant
	sent  map[string]bool
	parts map[partOf]*part
}

// tree is the drive after one seq. The caller holds the lock.
type tree struct {
	m     *Mem
	seq   int64
	nodes map[string]node
}

func (m *Mem) at(seq int64) *tree {
	t := &tree{m: m, seq: seq, nodes: map[string]node{}}
	for id, versions := range m.versions {
		for _, v := range slices.Backward(versions) {
			if v.entry.Rev <= seq {
				t.nodes[id] = v
				break
			}
		}
	}
	return t
}

// path returns where an entry is, and whether it and every folder above it exist.
func (t *tree) path(id string) (string, bool) {
	var parts []string
	for id != api.RootID {
		n, ok := t.nodes[id]
		if !ok || n.entry.Deleted {
			return "", false
		}
		parts = append(parts, n.entry.Name)
		id = n.entry.Parent
	}
	slices.Reverse(parts)
	return strings.Join(parts, "/"), true
}

// last is path, or for an entry that is gone where it was.
func (t *tree) last(id string) string {
	var parts []string
	for id != api.RootID {
		n, ok := t.nodes[id]
		if !ok {
			return ""
		}
		if n.entry.Deleted {
			parts = append(parts, n.entry.Path)
			break
		}
		parts = append(parts, n.entry.Name)
		id = n.entry.Parent
	}
	slices.Reverse(parts)
	return strings.Join(parts, "/")
}

func (t *tree) child(parent, name string) (node, bool) {
	for _, n := range t.nodes {
		if n.entry.Parent == parent && !n.entry.Deleted && names.Fold(n.entry.Name) == names.Fold(name) {
			return n, true
		}
	}
	return node{}, false
}

// find returns the entry at exactly this path.
func (t *tree) find(p string) (node, bool) {
	parent := api.RootID
	var n node
	for part := range strings.SplitSeq(p, "/") {
		var ok bool
		if n, ok = t.child(parent, part); !ok || n.entry.Name != part {
			return node{}, false
		}
		parent = n.entry.ID
	}
	n.entry.Path = p
	return n, true
}

func (t *tree) live() []node {
	var all []node
	for id, n := range t.nodes {
		if p, ok := t.path(id); ok {
			n.entry.Path = p
			all = append(all, n)
		}
	}
	slices.SortFunc(all, func(a, b node) int { return strings.Compare(a.entry.Path, b.entry.Path) })
	return all
}

func notFound() error { return api.Errorf(api.CodeNotFound, "There is nothing there.") }

func (v *view) sees(p string) bool { return names.Within(p, v.grant.Prefix) }

// saw reports whether an entry was inside after a seq.
func (v *view) saw(id string, seq int64) bool {
	p, alive := v.m.at(seq).path(id)
	return v.grant.Prefix == "" || alive && v.sees(p)
}

const memEpoch = "mem"

// snapshot needs the lock.
func (v *view) snapshot() *api.Snapshot {
	return &api.Snapshot{Epoch: memEpoch, Seq: v.m.seq}
}

func (v *view) Info(context.Context) (api.DriveInfo, error) {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	return api.DriveInfo{
		ID: "drv_mem", Name: v.m.name, Seq: v.m.seq, Epoch: memEpoch, Prefix: v.grant.Prefix, Write: !v.grant.ReadOnly,
		Limits: api.Limits{MaxFileSize: 1 << 40},
	}, nil
}

func (v *view) Stat(_ context.Context, p string) (api.Entry, error) {
	p, err := names.Clean(p)
	if err != nil {
		return api.Entry{}, err
	}
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	n, ok := v.m.at(v.m.seq).find(p)
	if !ok || !v.sees(p) {
		return api.Entry{}, notFound()
	}
	return v.veil(n.entry), nil
}

func (v *view) StatID(_ context.Context, id string) (api.Entry, error) {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	t := v.m.at(v.m.seq)
	p, ok := t.path(id)
	if !ok || p == "" || !v.sees(p) {
		return api.Entry{}, notFound()
	}
	e := t.nodes[id].entry
	e.Path = p
	return v.veil(e), nil
}

func pageLimit(limit int) int {
	if limit <= 0 || limit > api.MaxPage {
		return api.MaxPage
	}
	return limit
}

func (v *view) List(_ context.Context, opt api.ListOptions) (api.EntryPage, error) {
	var glob *regexp.Regexp
	var err error
	if opt.Folder != "" {
		if opt.Folder, err = names.Clean(opt.Folder); err != nil {
			return api.EntryPage{}, err
		}
	}
	if opt.Gone != "" {
		if opt.Gone, err = names.Clean(opt.Gone); err != nil {
			return api.EntryPage{}, err
		}
	}
	if opt.Glob != "" {
		if glob, err = names.Glob(opt.Glob); err != nil {
			return api.EntryPage{}, err
		}
	}
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	seq := v.m.seq
	if opt.AsOf > 0 {
		seq = min(seq, opt.AsOf)
	}
	t := v.m.at(seq)
	if opt.Deleted && opt.Gone != "" {
		return api.EntryPage{Entries: []api.Entry{}, Snapshot: v.snapshot(), Gone: v.gone(t, opt)}, nil
	}
	var from []node
	if opt.Deleted {
		for _, n := range t.nodes {
			if n.entry.Deleted {
				from = append(from, n)
			}
		}
		slices.SortFunc(from, func(a, b node) int {
			return strings.Compare(a.entry.Path+"\x00"+a.entry.ID, b.entry.Path+"\x00"+b.entry.ID)
		})
	} else {
		from = t.live()
		if opt.Folder != "" {
			n, ok := t.find(opt.Folder)
			if !ok || n.entry.Kind != api.Folder || !(v.sees(opt.Folder) || names.Within(v.grant.Prefix, opt.Folder)) {
				return api.EntryPage{}, notFound()
			}
		}
	}
	page := api.EntryPage{Entries: []api.Entry{}, Snapshot: v.snapshot()}
	last := ""
	for _, n := range from {
		p := n.entry.Path
		key := p + "\x00" + n.entry.ID
		folder, _ := names.Split(p)
		switch {
		case !v.sees(p), opt.Deleted && !v.knew(t, n.entry.ID), !names.Within(p, opt.Folder), p == opt.Folder && !opt.Deleted,
			!opt.Recursive && !opt.Deleted && folder != opt.Folder,
			glob != nil && !glob.MatchString(p), opt.Cursor != "" && key <= opt.Cursor:
			continue
		}
		if len(page.Entries) == pageLimit(opt.Limit) {
			page.Cursor = last
			break
		}
		page.Entries = append(page.Entries, v.veil(n.entry))
		last = key
	}
	return page, nil
}

// gone lists what was at a path when it went away, the last first.
func (v *view) gone(t *tree, opt api.ListOptions) []api.Gone {
	found := []api.Gone{}
	for id, n := range t.nodes {
		if _, alive := t.path(id); alive || t.last(id) != opt.Gone || !v.knew(t, id) {
			continue
		}
		top, with := n.entry, ""
		for !top.Deleted {
			top = t.nodes[top.Parent].entry
			with = top.Path
		}
		n.entry.Path, n.entry.Deleted = opt.Gone, true
		found = append(found, api.Gone{Entry: v.veil(n.entry), Seq: top.Rev, Time: v.m.commits[top.Rev].Time, By: top.Actor, With: with})
	}
	slices.SortFunc(found, func(a, b api.Gone) int {
		return cmp.Or(cmp.Compare(b.Seq, a.Seq), strings.Compare(a.Entry.ID, b.Entry.ID))
	})
	return found[:min(pageLimit(opt.Limit), len(found))]
}

// revision finds one version of an entry that this caller can see now, or that
// it could see before the entry was deleted.
func (v *view) revision(id string, rev int64) (node, error) {
	t := v.m.at(v.m.seq)
	p, alive := t.last(id), true
	if _, alive = t.path(id); !alive && rev == 0 || !v.knew(t, id) {
		return node{}, notFound()
	}
	for _, n := range slices.Backward(v.m.versions[id]) {
		if (rev == 0 || n.entry.Rev == rev) && !n.entry.Deleted {
			n.entry.Path = p
			return n, nil
		}
	}
	return node{}, notFound()
}

func (v *view) Manifest(_ context.Context, id string, rev int64) (api.Manifest, error) {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	n, err := v.revision(id, rev)
	if err != nil {
		return api.Manifest{}, err
	}
	if n.entry.Kind != api.File {
		return api.Manifest{}, api.Errorf(api.CodeInvalid, "%s is a folder.", n.entry.Path)
	}
	return api.Manifest{Entry: v.veil(n.entry), Blocks: append([]string{}, n.blocks...)}, nil
}

func (v *view) holds(hash string) bool {
	if v.sent[hash] {
		return true
	}
	for id, versions := range v.m.versions {
		for _, n := range versions {
			if slices.Contains(n.blocks, hash) {
				if _, err := v.revision(id, n.entry.Rev); err == nil {
					return true
				}
			}
		}
	}
	return false
}

func (v *view) ReadBlock(_ context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	data, ok := v.m.blocks[hash]
	if !ok || !v.holds(hash) && !v.waits(hash) {
		return nil, notFound()
	}
	if offset < 0 || offset > int64(len(data)) {
		return nil, api.Errorf(api.CodeInvalid, "That range is outside the block.")
	}
	data = data[offset:]
	if length >= 0 && length < int64(len(data)) {
		data = data[:length]
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (v *view) MissingBlocks(_ context.Context, hashes []string) ([]string, error) {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	missing := []string{}
	for _, hash := range hashes {
		if !api.ValidHash(hash) {
			return nil, api.Errorf(api.CodeInvalid, "Block hashes are 64 lowercase hex characters.")
		}
		if !v.holds(hash) && !slices.Contains(missing, hash) {
			missing = append(missing, hash)
		}
	}
	return missing, nil
}

func (v *view) PutBlock(_ context.Context, hash string, data []byte) error {
	if v.grant.ReadOnly {
		return api.Errorf(api.CodeForbidden, "This access is read only.")
	}
	if len(data) == 0 || len(data) > api.BlockSize || api.HashBlock(data) != hash {
		return api.Errorf(api.CodeInvalid, "The block does not match its hash or is too long.")
	}
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	v.m.blocks[hash] = bytes.Clone(data)
	v.sent[hash] = true
	return nil
}

// veil takes out of an entry the id of one that the caller cannot see. The
// caller holds the lock.
func (v *view) veil(e api.Entry) api.Entry {
	if v.grant.Prefix != "" && e.CopyOf != "" {
		if !v.knew(v.m.at(v.m.seq), e.CopyOf) {
			e.CopyOf = ""
		}
	}
	return e
}

func (v *view) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	result, err := v.commit(ctx, req)
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	result.Results = slices.Clone(result.Results) // the stored answer keeps the ids
	for i, r := range result.Results {
		result.Results[i].Entry = v.veil(r.Entry)
		if r.Copy != nil {
			copied := v.veil(*r.Copy)
			result.Results[i].Copy = &copied
		}
	}
	if refusal, ok := err.(*api.Error); ok {
		told := *refusal // a caller cannot change a recorded withdrawal or refusal
		if refusal.Current != nil {
			current := v.veil(*refusal.Current)
			told.Current = &current
		}
		err = &told
	}
	return result, err
}

func (v *view) commit(_ context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if v.grant.ReadOnly {
		return api.CommitResult{}, api.Errorf(api.CodeForbidden, "This access is read only.")
	}
	if req.Key == "" || len(req.Ops) == 0 && req.AnswerFor == nil || len(req.Ops) > api.MaxOps {
		return api.CommitResult{}, api.Errorf(api.CodeInvalid, "A commit needs a key and between 1 and %d operations.", api.MaxOps)
	}
	if len(req.Reads) > api.MaxReads || len(req.Undoes) > api.MaxUndoes {
		return api.CommitResult{}, api.Errorf(api.CodeInvalid, "A commit can name at most %d reads and take back at most %d commits.", api.MaxReads, api.MaxUndoes)
	}
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	return v.commitLocked(req)
}

func (v *view) commitLocked(req api.CommitRequest) (api.CommitResult, error) {
	m := v.m
	who := v.grant.Actor
	key := commitKey{who.User, who.Kind, who.Label, v.grant.Prefix, req.Key}
	hash, err := req.RequestHash()
	if err != nil {
		return api.CommitResult{}, err
	}
	if w := req.WithdrawIf; w != nil && w.Epoch != memEpoch {
		return api.CommitResult{}, api.Errorf(api.CodeStale, "The drive was restored. Check the pending save again.")
	}
	if done, ok := m.keys[key]; ok {
		if done.hash != hash {
			return api.CommitResult{}, api.Errorf(api.CodeKeyReused, "That commit key was already used for a different change.")
		}
		return done.result, done.err
	}
	if h, first := m.holding(key); h != nil {
		if hashOf(first) != hash {
			return api.CommitResult{}, api.Errorf(api.CodeKeyReused, "That commit key was already used for a different change.")
		}
		if w := req.WithdrawIf; w != nil && w.Hold == h.ID && h.Reason == api.HeldByRule &&
			len(h.commits) == 1 && h.commits[0].view == v && h.commits[0].same < 0 && w.Covers(first.Ops) {
			i := slices.Index(m.holds, h)
			m.holds = slices.Delete(m.holds, i, i+1)
			refusal := api.Withdrawn(h.ID)
			m.keys[key] = keyed{hash: hash, err: refusal}
			return api.CommitResult{}, refusal
		}
		return api.CommitResult{}, h.answer()
	}
	if req.AnswerFor != nil {
		return api.CommitResult{}, api.Errorf(api.CodeNotFound, "There is no recorded answer for that change.")
	}
	for _, seq := range req.Undoes {
		if !v.seesCommit(seq) {
			return api.CommitResult{}, api.Errorf(api.CodeInvalid, "There is no commit %d to take back.", seq)
		}
	}
	req.Ops = slices.Clone(req.Ops)
	for i := range req.Ops {
		if m.settling != 0 {
			req.Ops[i].Base = min(req.Ops[i].Base, m.seen)
		} else if ahead, ok := api.Ahead(req.Ops[i].Base, m.seq).(*api.Error); ok {
			ahead.Op = i
			return api.CommitResult{}, ahead
		}
	}
	reads := v.visible(req.Reads)
	actor := v.grant.Actor
	if req.Session != "" {
		actor.Session = names.Line(req.Session)
	}
	past, err := names.Past(req.Past, actor.Kind)
	if err != nil {
		return api.CommitResult{}, err
	}
	message := names.Text(req.Message)
	c := &commit{view: v, tree: m.at(m.seq), before: m.at(m.seq), seq: m.seq + 1, actor: actor, message: message, undo: len(req.Undoes) > 0, past: past, now: m.now().UTC()}
	result := api.CommitResult{Seq: m.seq}
	sharedDelete := false
	for i, op := range req.Ops {
		logged, gone := len(c.log), len(c.gone)
		c.op = i
		done, err := c.apply(op)
		for _, r := range c.log[logged:] {
			if err == nil && r.change.Kind != api.OpDelete {
				err = names.Allow(r.after)
			}
		}
		if err != nil {
			if refusal, ok := err.(*api.Error); ok {
				refusal.Op = i
			}
			return api.CommitResult{}, err
		}
		if req.Deletes == api.GuardHold && op.Kind == api.OpDelete && op.ID != "" && op.Path != "" {
			for _, f := range c.gone[gone:] {
				if m.sharedFiles[f.ID] == f.Rev {
					sharedDelete = true
				}
			}
		}
		result.Results = append(result.Results, done)
	}
	if c.undo {
		// Another save can claim a file without a new revision. Include
		// the files deleted along with their folder in the reviewed set.
		shared := map[string]int64{}
		for _, f := range c.gone {
			if m.sharedFiles[f.ID] == f.Rev {
				shared[f.ID] = f.Rev
			}
		}
		if !maps.Equal(shared, req.SharedUndo) {
			return api.CommitResult{}, api.Errorf(api.CodeStale, "The files requested by another save changed. Review this undo again.")
		}
	}
	if err := c.fits(); err != nil {
		return api.CommitResult{}, err
	}
	if m.settling != 0 {
		if c.skipped != nil && len(c.log) == 0 {
			return api.CommitResult{}, c.skipped
		}
		for _, f := range c.gone {
			delete(m.kept, f.ID)
		}
	}
	if err := v.judge(c, key, req, result.Results); err != nil {
		return api.CommitResult{}, err
	}
	if err := v.guard(c, key, req, sharedDelete); err != nil {
		return api.CommitResult{}, err
	}
	// Check before recording this commit. Two operations in one request
	// do not count as independent requests for the same new file.
	m.shareCreates(req.Ops, result.Results, api.Unchanged)
	if len(c.log) > 0 {
		m.seq = c.seq
		result.Seq = c.seq
		m.nextID += c.made
		m.noteMade(c)
		for id, n := range c.tree.nodes {
			if n.entry.Rev == c.seq {
				delete(m.sharedFiles, id)
				m.versions[id] = append(m.versions[id], n)
			}
		}
		maps.Copy(m.blocks, c.blocks)
		m.log = append(m.log, c.log...)
		m.commits[c.seq] = api.Commit{Seq: c.seq, Actor: actor, Message: message, Time: c.now, Reads: reads, Undoes: slices.Clone(req.Undoes), Past: past}
		close(m.changed)
		m.changed = make(chan struct{})
	}
	m.did = c
	m.keys[key] = keyed{hash: hash, result: result}
	return result, nil
}

func hashOf(req api.CommitRequest) [32]byte {
	hash, _ := req.RequestHash()
	return hash
}

// visible keeps the reads this caller can see, once each.
func (v *view) visible(reads []api.Read) []api.Read {
	var kept []api.Read
	for _, r := range reads {
		if n, err := v.revision(r.ID, r.Rev); err == nil && n.entry.Kind == api.File && r.Rev != 0 && !slices.Contains(kept, r) {
			kept = append(kept, r)
		}
	}
	return kept
}

func (v *view) seesCommit(seq int64) bool {
	return slices.ContainsFunc(v.m.log, func(r record) bool {
		_, seen := v.shown(r)
		return seen && r.change.Seq == seq
	})
}

func (v *view) CommitAt(_ context.Context, seq int64) (api.Commit, error) {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	for _, r := range v.m.log {
		if _, ok := v.shown(r); ok && r.change.Seq == seq {
			c := v.m.commits[seq]
			c.Reads = v.visible(c.Reads)
			c.Undoes = slices.DeleteFunc(slices.Clone(c.Undoes), func(n int64) bool { return !v.seesCommit(n) })
			if v.hidden(seq) {
				c.Message, c.Past = "", nil
			}
			return c, nil
		}
	}
	return api.Commit{}, notFound()
}

type commit struct {
	*view
	tree, before *tree
	seq          int64
	actor        api.Actor
	message      string
	past         *api.Past
	undo         bool
	now          time.Time
	made         int
	op           int // which op of the request is running
	log          []record
	blocks       map[string][]byte
	gone         []api.Entry // files deleted
	skipped      error       // why an approved delete kept something
}

func (c *commit) save(kind api.OpKind, n node, from string) api.Entry {
	prev := int64(0)
	if old, ok := c.before.nodes[n.entry.ID]; ok {
		prev = old.entry.Rev
	}
	var r record
	above := func() map[string]string {
		all := map[string]string{}
		for id := c.tree.nodes[n.entry.ID].entry.Parent; id != api.RootID; id = c.tree.nodes[id].entry.Parent {
			all[id], _ = c.tree.path(id)
		}
		return all
	}
	if p, ok := c.tree.path(n.entry.ID); ok {
		r.was, r.from = p, above()
	}
	n.entry.Rev, n.entry.Actor = c.seq, c.actor
	c.tree.nodes[n.entry.ID] = n
	r.before, r.n, r.by = from, len(c.log), c.op
	if p, ok := c.tree.path(n.entry.ID); ok {
		n.entry.Path = p
		r.after, r.into = p, above()
	}
	c.tree.nodes[n.entry.ID] = n
	r.change = api.Change{Seq: c.seq, Kind: kind, Entry: n.entry, PrevRev: prev, Message: c.message, Undo: c.undo, Past: c.past, Time: c.now}
	if kind == api.OpMove {
		r.change.From = from
	}
	c.log = append(c.log, r)
	return n.entry
}

func (c *commit) writable(p string) error {
	if !c.sees(p) {
		return api.Errorf(api.CodeForbidden, "This access covers only %s.", c.grant.Prefix)
	}
	return nil
}

// folder returns the id of the folder at p, making it and its parents.
func (c *commit) folder(p string) (string, error) {
	parent := api.RootID
	if p == "" {
		return parent, nil
	}
	at := ""
	for part := range strings.SplitSeq(p, "/") {
		at = strings.TrimPrefix(at+"/"+part, "/")
		n, ok := c.tree.child(parent, part)
		if !ok {
			if err := c.writable(at); err != nil {
				return "", err
			}
			c.made++
			n = node{entry: api.Entry{ID: "ent_" + strconv.Itoa(c.m.nextID+c.made), Parent: parent, Name: part, Kind: api.Folder, ModTime: c.now}}
			c.save(api.OpMkdir, n, "")
		} else if n.entry.Kind != api.Folder {
			return "", c.taken(n)
		} else if n.entry.Name != part {
			err := c.taken(n)
			var refusal *api.Error
			if errors.As(err, &refusal) {
				refusal.Message += " Write its name the same way, with the same upper and lower case."
			}
			return "", err
		}
		parent = n.entry.ID
	}
	return parent, nil
}

func (c *commit) taken(n node) error {
	n.entry.Path = c.tree.last(n.entry.ID)
	if n.entry.Rev == c.seq {
		old, ok := c.before.find(n.entry.Path)
		if !ok || old.entry.ID != n.entry.ID {
			return api.Errorf(api.CodeExists, "An earlier operation in this commit already used %s.", n.entry.Path)
		}
		n = old
	}
	err := api.Errorf(api.CodeExists, "%s is already there.", n.entry.Path)
	err.Current = &n.entry
	return err
}

func (c *commit) stale(n node) error {
	what := "changed"
	if n.entry.Deleted {
		what = "was deleted"
	}
	err := api.Errorf(api.CodeStale, "%s %s since you read it. Read it again, then redo your change.", n.entry.Path, what)
	err.Current = &n.entry
	return err
}

// notMerged is stale with what kept the two versions from being merged.
func (c *commit) notMerged(n node, why string) error {
	if why == "" {
		return c.stale(n)
	}
	err := api.Errorf(api.CodeStale, "%s changed since you read it. %s Read it again, then redo your change.", n.entry.Path, why)
	err.Current = &n.entry
	return err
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
		n, ok = c.tree.find(op.Path)
		return n, ok, nil
	}
	n, ok = c.tree.nodes[op.ID]
	if !ok {
		return n, false, notFound()
	}
	p, alive := c.tree.path(op.ID)
	if !alive {
		p, n.entry.Deleted = c.tree.last(op.ID), true
	}
	n.entry.Path = p
	if !c.knew(c.tree, op.ID) {
		return n, false, notFound()
	}
	if op.Path != "" && op.Path != p {
		return n, false, c.stale(n)
	}
	return n, true, nil
}

// base is the rev that Base must match.
func (c *commit) base(n node) int64 {
	if old, ok := c.before.nodes[n.entry.ID]; ok {
		return old.entry.Rev
	}
	return 0
}

func (c *commit) apply(op api.Op) (api.OpResult, error) {
	switch op.OnConflict {
	case "", api.Refuse, api.Merge, api.Copy:
	default:
		return api.OpResult{}, api.Errorf(api.CodeInvalid, "on_conflict must be refuse, merge or copy.")
	}
	switch op.Kind {
	case api.OpPut:
		return c.put(op)
	case api.OpMkdir:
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
		n := c.tree.nodes[id]
		n.entry.Path = p
		if len(c.log) == logged {
			return api.OpResult{Outcome: api.Unchanged, Entry: n.entry}, nil
		}
		return api.OpResult{Outcome: api.Applied, Entry: n.entry}, nil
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

func (c *commit) content(content *api.Content) ([]string, error) {
	if content == nil || content.Size < 0 {
		return nil, api.Errorf(api.CodeInvalid, "A put needs content.")
	}
	if len(content.Blocks) == 0 {
		if int64(len(content.Inline)) != content.Size || len(content.Inline) > api.MaxInline {
			return nil, api.Errorf(api.CodeInvalid, "Inline content must match its size and be at most %d bytes.", api.MaxInline)
		}
		return c.keep(content.Inline), nil
	}
	if int64(len(content.Blocks)) != api.BlockCount(content.Size) || len(content.Inline) > 0 {
		return nil, api.Errorf(api.CodeInvalid, "The blocks do not match the size.")
	}
	var missing []string
	for i, hash := range content.Blocks {
		data, ok := c.blocks[hash]
		if !ok {
			data, ok = c.m.blocks[hash]
			ok = ok && c.holds(hash)
		}
		if !ok {
			missing = append(missing, hash)
		} else if int64(len(data)) != api.BlockLen(content.Size, int64(i)) {
			return nil, api.Errorf(api.CodeInvalid, "The blocks do not match the size.")
		}
	}
	if len(missing) > 0 {
		err := api.Errorf(api.CodeMissing, "Send the missing blocks, then commit again.")
		err.Blocks = missing
		return nil, err
	}
	return content.Blocks, nil
}

func (c *commit) keep(data []byte) []string {
	if c.blocks == nil {
		c.blocks = map[string][]byte{}
	}
	var hashes []string
	for block := range slices.Chunk(data, api.BlockSize) {
		hash := api.HashBlock(block)
		c.blocks[hash] = bytes.Clone(block)
		hashes = append(hashes, hash)
	}
	return hashes
}

func (c *commit) read(blocks []string) []byte {
	var all []byte
	for _, hash := range blocks {
		data, ok := c.blocks[hash]
		if !ok {
			data = c.m.blocks[hash]
		}
		all = append(all, data...)
	}
	return all
}

func (c *commit) put(op api.Op) (api.OpResult, error) {
	blocks, err := c.content(op.Content)
	if err != nil {
		return api.OpResult{}, err
	}
	n, ok, err := c.target(op)
	if err != nil {
		return api.OpResult{}, err
	}
	fill := func(n node) node {
		n.blocks = blocks
		n.entry.Size, n.entry.CID = op.Content.Size, api.ContentID(op.Content.Size, blocks)
		n.entry.Exec, n.entry.ModTime = op.Exec, c.now
		if op.ModTime != nil {
			n.entry.ModTime = op.ModTime.UTC()
		}
		return n
	}
	if !ok {
		if op.Base != 0 {
			gone := node{entry: api.Entry{Path: op.Path, Deleted: true}}
			if op.OnConflict != api.Merge && op.OnConflict != api.Copy {
				return api.OpResult{}, c.stale(gone)
			}
		}
		p, _ := names.Clean(op.Path)
		return c.create(p, fill(node{}), op.OnConflict)
	}
	if n.entry.Kind != api.File {
		return api.OpResult{}, c.taken(n)
	}
	want := fill(n)
	if n.entry.Deleted {
		if op.OnConflict != api.Merge && op.OnConflict != api.Copy {
			return api.OpResult{}, c.stale(n)
		}
		if other, used := c.at(n.entry.Path); used && op.OnConflict == api.Copy && other.entry.Kind == api.File {
			return c.copyBeside(other, want)
		}
		e, err := c.revive(want, n.entry.Path)
		return api.OpResult{Outcome: api.Merged, Entry: e}, err
	}
	if want.entry.CID == n.entry.CID && want.entry.Exec == n.entry.Exec {
		return api.OpResult{Outcome: api.Unchanged, Entry: n.entry}, nil
	}
	if op.Base == c.base(n) {
		return api.OpResult{Outcome: api.Applied, Entry: c.save(api.OpPut, want, n.entry.Path)}, nil
	}
	why := ""
	if op.Base != 0 && (op.OnConflict == api.Merge || op.OnConflict == api.Copy) {
		versions := c.m.versions[n.entry.ID]
		for i, old := range versions {
			if old.entry.Rev != op.Base {
				continue
			}
			end := c.m.seq
			if i+1 < len(versions) {
				end = versions[i+1].entry.Rev - 1
			}
			if !c.saw(n.entry.ID, old.entry.Rev) && !c.saw(n.entry.ID, end) {
				break
			}
			merged, clear := merge.Merge(n.entry.Path, c.read(old.blocks), c.read(n.blocks), c.read(blocks))
			if !clear {
				why = merge.Why(n.entry.Path, c.read(old.blocks), c.read(n.blocks), c.read(blocks))
				break
			}
			if op.Exec == old.entry.Exec {
				op.Exec = n.entry.Exec
			}
			blocks = c.keep(merged)
			op.Content = &api.Content{Size: int64(len(merged))}
			want = fill(n)
			if want.entry.CID == n.entry.CID && want.entry.Exec == n.entry.Exec {
				return api.OpResult{Outcome: api.Unchanged, Entry: n.entry}, nil
			}
			return api.OpResult{Outcome: api.Merged, Entry: c.save(api.OpPut, want, n.entry.Path)}, nil
		}
	}
	if op.OnConflict != api.Copy {
		if op.Base == 0 {
			return api.OpResult{}, c.taken(n)
		}
		return api.OpResult{}, c.notMerged(n, why)
	}
	done, err := c.copyBeside(n, want)
	done.Reason = why
	return done, err
}

// at finds what is in the way at a path, in any case.
func (c *commit) at(p string) (node, bool) {
	folder, name := names.Split(p)
	parent := api.RootID
	if folder != "" {
		n, ok := c.tree.find(folder)
		if !ok {
			return node{}, false
		}
		parent = n.entry.ID
	}
	n, ok := c.tree.child(parent, name)
	n.entry.Path = strings.TrimPrefix(folder+"/"+n.entry.Name, "/")
	return n, ok
}

// copyBeside keeps content that could not go into n in a new file next to it.
func (c *commit) copyBeside(n, want node) (api.OpResult, error) {
	who := c.actor.Name
	if c.actor.Label != "" {
		who = c.actor.Label
	}
	folder, name := names.Split(n.entry.Path)
	for i := 1; ; i++ {
		p := strings.TrimPrefix(folder+"/"+names.Conflict(name, who, c.now.Format(time.DateOnly), i), "/")
		if other, used := c.at(p); used {
			if other.entry.CID == want.entry.CID && other.entry.Exec == want.entry.Exec && other.entry.Kind == api.File && other.entry.CopyOf == n.entry.ID {
				return api.OpResult{Outcome: api.Copied, Entry: n.entry, Copy: &other.entry}, nil
			}
			continue
		}
		if cut, ok := names.ConflictIn(folder, name, who, c.now.Format(time.DateOnly), i); ok {
			if other, used := c.at(cut); used {
				if other.entry.CID == want.entry.CID && other.entry.Exec == want.entry.Exec && other.entry.Kind == api.File && other.entry.CopyOf == n.entry.ID {
					return api.OpResult{Outcome: api.Copied, Entry: n.entry, Copy: &other.entry}, nil
				}
				continue
			}
			p = cut
		}
		want.entry.CopyOf = n.entry.ID
		done, err := c.create(p, want, api.Refuse)
		return api.OpResult{Outcome: api.Copied, Entry: n.entry, Copy: &done.Entry}, err
	}
}

func (c *commit) create(p string, n node, onConflict api.OnConflict) (api.OpResult, error) {
	folder, name := names.Split(p)
	parent, err := c.folder(folder)
	if err != nil {
		return api.OpResult{}, err
	}
	if other, ok := c.tree.child(parent, name); ok {
		if onConflict == api.Copy && other.entry.Kind == api.File {
			other.entry.Path = strings.TrimPrefix(folder+"/"+other.entry.Name, "/")
			return c.copyBeside(other, n)
		}
		return api.OpResult{}, c.taken(other)
	}
	c.made++
	n.entry.ID, n.entry.Parent, n.entry.Name = "ent_"+strconv.Itoa(c.m.nextID+c.made), parent, name
	n.entry.Kind, n.entry.Deleted = api.File, false
	return api.OpResult{Outcome: api.Applied, Entry: c.save(api.OpPut, n, "")}, nil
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
	if other, ok := c.tree.child(parent, name); ok {
		return api.Entry{}, c.taken(other)
	}
	n.entry.Parent, n.entry.Name, n.entry.Deleted = parent, name, false
	return c.save(api.OpRestore, n, ""), nil
}

func (c *commit) expect(op api.Op) (api.OpResult, error) {
	if op.ID == "" || op.Path == "" || op.Base != 0 || op.Content != nil {
		return api.OpResult{}, api.Errorf(api.CodeInvalid, "Name the folder by id and path. Use base 0 and no content.")
	}
	n, _, err := c.target(op)
	if err != nil {
		return api.OpResult{}, err
	}
	if n.entry.Kind != api.Folder {
		return api.OpResult{}, api.Errorf(api.CodeInvalid, "Only a folder can be expected.")
	}
	if n.entry.Deleted {
		return api.OpResult{}, c.stale(n)
	}
	return api.OpResult{Outcome: api.Unchanged, Entry: n.entry}, nil
}

func (c *commit) existing(op api.Op) (node, error) {
	n, ok, err := c.target(op)
	switch {
	case err != nil:
		return n, err
	case !ok:
		return n, notFound()
	case n.entry.Path == c.grant.Prefix:
		return n, api.Errorf(api.CodeForbidden, "This access covers only what is in %s.", c.grant.Prefix)
	}
	return n, nil
}

func (c *commit) move(op api.Op) (api.OpResult, error) {
	n, err := c.existing(op)
	if err != nil {
		return api.OpResult{}, err
	}
	to, err := names.Clean(op.To)
	if err != nil {
		return api.OpResult{}, err
	}
	if err := c.writable(to); err != nil {
		return api.OpResult{}, err
	}
	if n.entry.Deleted {
		return api.OpResult{}, c.stale(n)
	}
	if err := c.into(op, to); err != nil {
		return api.OpResult{}, err
	}
	from := n.entry.Path
	if from == to {
		return api.OpResult{Outcome: api.Unchanged, Entry: n.entry}, nil
	}
	if op.Base != c.base(n) {
		return api.OpResult{}, c.stale(n)
	}
	if names.Within(to, from) {
		return api.OpResult{}, api.Errorf(api.CodeInvalid, "A folder cannot move into itself.")
	}
	folder, name := names.Split(to)
	parent, err := c.folder(folder)
	if err != nil {
		return api.OpResult{}, err
	}
	if other, ok := c.tree.child(parent, name); ok && other.entry.ID != n.entry.ID {
		return api.OpResult{}, c.taken(other)
	}
	n.entry.Parent, n.entry.Name = parent, name
	return api.OpResult{Outcome: api.Applied, Entry: c.save(api.OpMove, n, from)}, nil
}

// fits refuses a commit that would leave an entry at a longer path than a
// request can name. What was too long before may stay or get shorter.
func (c *commit) fits() error {
	first, last := map[string]string{}, map[string]int{}
	for i, r := range c.log {
		id := r.change.Entry.ID
		if _, ok := first[id]; !ok {
			first[id] = r.after
		}
		last[id] = i
	}
	longer := func(id, p string) bool {
		was := first[id]
		if _, known := c.before.nodes[id]; known {
			was = c.before.last(id)
		}
		return len(p) > names.MaxPath && len(p) > len(was)
	}
	bad := -1
	for _, n := range c.tree.live() {
		if !longer(n.entry.ID, n.entry.Path) {
			continue
		}
		id := n.entry.ID
		for {
			if i, changed := last[id]; changed {
				if bad < 0 || i < bad {
					bad = i
				}
				break
			}
			id = c.tree.nodes[id].entry.Parent
		}
	}
	if bad < 0 {
		return nil
	}
	refusal := names.TooLong(c.log[bad].change.Entry.Name)
	refusal.Op = c.log[bad].by
	return refusal
}

func (c *commit) delete(op api.Op) (api.OpResult, error) {
	n, err := c.existing(op)
	settling := c.m.settling != 0
	if err != nil {
		if settling && api.CodeOf(err) == api.CodeStale && !n.entry.Deleted {
			return c.keepHeld(n, err), nil
		}
		return api.OpResult{}, err
	}
	if n.entry.Deleted {
		return api.OpResult{Outcome: api.Unchanged, Entry: n.entry}, nil
	}
	if n.entry.Kind == api.File && op.Base != c.base(n) {
		if settling {
			return c.keepHeld(n, c.stale(n)), nil
		}
		return api.OpResult{}, c.stale(n)
	}
	if n.entry.Kind == api.Folder && settling {
		return c.deleteUnchanged(n, op.Base), nil
	}
	if n.entry.Kind == api.Folder && (c.changedInside(n.entry.ID, op.Base) || c.changedMovedIn(n, op.Base)) {
		return api.OpResult{}, c.stale(n)
	}
	result := api.OpResult{Outcome: api.Applied}
	if n.entry.Kind == api.Folder {
		files := 0
		for _, below := range c.tree.live() {
			if below.entry.Kind == api.File && names.Within(below.entry.Path, n.entry.Path) {
				files++
			}
		}
		result.Files = &files
	}
	result.Entry = c.drop(n)
	return result, nil
}

func (c *commit) drop(n node) api.Entry {
	from := n.entry.Path
	for _, below := range c.tree.live() {
		if below.entry.Kind == api.File && names.Within(below.entry.Path, from) {
			c.gone = append(c.gone, below.entry)
		}
	}
	n.entry.Deleted = true
	return c.save(api.OpDelete, n, from)
}

// keepHeld leaves what an approved delete names as it is, since it changed.
func (c *commit) keepHeld(n node, why error) api.OpResult {
	if c.skipped == nil {
		c.skipped = why
	}
	for _, below := range c.tree.live() {
		if below.entry.Kind == api.File && names.Within(below.entry.Path, n.entry.Path) {
			c.m.kept[below.entry.ID] = true
		}
	}
	return api.OpResult{Outcome: api.Unchanged, Entry: n.entry}
}

// deleteUnchanged deletes what an approved delete of a folder still finds as it
// was, and keeps what changed since the rev base.
func (c *commit) deleteUnchanged(n node, base int64) api.OpResult {
	before := c.m.at(c.m.settling)
	changed := func(n node) bool {
		if n.entry.Rev <= c.m.settling {
			return n.entry.Rev > base
		}
		return before.nodes[n.entry.ID].entry.Rev > base
	}
	for id := n.entry.Parent; id != api.RootID; id = c.tree.nodes[id].entry.Parent {
		if changed(c.tree.nodes[id]) {
			return c.keepHeld(n, c.stale(n))
		}
	}
	var sweep func(n node) ([]node, bool)
	sweep = func(n node) (drop []node, kept bool) {
		if changed(n) {
			c.keepHeld(n, c.stale(n))
			return nil, true
		}
		if n.entry.Kind == api.File {
			return []node{n}, false
		}
		for _, child := range c.tree.live() {
			if child.entry.Parent == n.entry.ID {
				below, held := sweep(child)
				drop, kept = append(drop, below...), kept || held
			}
		}
		if kept {
			return drop, true
		}
		return []node{n}, false
	}
	drop, kept := sweep(n)
	for _, d := range drop {
		if e := c.drop(d); !kept {
			return api.OpResult{Outcome: api.Applied, Entry: e}
		}
	}
	return api.OpResult{Outcome: api.Unchanged, Entry: n.entry}
}

// changedInside reports whether a folder or anything in it changed after a seq,
// wherever the folder was at the time. So does being gone for a while with a folder
// above it.
func (c *commit) changedInside(id string, after int64) bool {
	for _, r := range c.m.log {
		seq := r.change.Seq
		if seq <= after {
			continue
		}
		before, was := c.m.at(seq - 1).path(id)
		then := c.m.at(seq)
		now, is := then.path(id)
		_, made := then.nodes[id]
		if made && !is || r.change.Entry.ID == id || was && r.before != "" && names.Within(r.before, before) || is && r.after != "" && names.Within(r.after, now) {
			return true
		}
	}
	return false
}

// changedMovedIn is changedInside for the folders that this commit has moved
// into n.
func (c *commit) changedMovedIn(n node, after int64) bool {
	return slices.ContainsFunc(c.log, func(r record) bool {
		if r.change.Kind != api.OpMove || r.change.Entry.Kind != api.Folder {
			return false
		}
		p, there := c.tree.path(r.change.Entry.ID)
		return there && names.Within(p, n.entry.Path) && c.changedInside(r.change.Entry.ID, after)
	})
}

func (c *commit) restore(op api.Op) (api.OpResult, error) {
	n, err := c.existing(op)
	if err != nil {
		return api.OpResult{}, err
	}
	if op.Base != c.base(n) {
		return api.OpResult{}, c.stale(n)
	}
	from, deleted := n.entry.Path, n.entry.Deleted
	if op.RestoreRev != 0 && n.entry.Kind == api.File {
		old, err := c.revision(n.entry.ID, op.RestoreRev)
		if err != nil {
			return api.OpResult{}, err
		}
		if !deleted && old.entry.CID == n.entry.CID && old.entry.Exec == n.entry.Exec {
			return api.OpResult{Outcome: api.Unchanged, Entry: n.entry}, nil
		}
		n.blocks = old.blocks
		n.entry.Size, n.entry.CID, n.entry.Exec, n.entry.ModTime = old.entry.Size, old.entry.CID, old.entry.Exec, old.entry.ModTime
	} else if !deleted {
		return api.OpResult{Outcome: api.Unchanged, Entry: n.entry}, nil
	}
	if !deleted {
		return api.OpResult{Outcome: api.Applied, Entry: c.save(api.OpRestore, n, from)}, nil
	}
	to := from
	if op.To != "" {
		if to, err = names.Clean(op.To); err != nil {
			return api.OpResult{}, err
		}
		if err := c.into(op, to); err != nil {
			return api.OpResult{}, err
		}
	}
	e, err := c.revive(n, to)
	return api.OpResult{Outcome: api.Applied, Entry: e}, err
}

// shown is a change as this caller sees it. It depends on where the entry was
// before and after the whole commit, whatever happened to it in between.
func (v *view) shown(r record) (api.Change, bool) {
	c := r.change
	if v.grant.Prefix == "" {
		return c, true
	}
	p := v.part(c.Seq, c.Entry.ID)
	was, is := v.within(c.Seq, r.n, r.was, r.from), v.within(c.Seq, r.n, r.after, r.into)
	leaves := func(path string) {
		_, name := names.Split(path)
		c.Kind, c.Entry.Path, c.Entry.Name, c.Entry.Parent, c.Entry.Deleted, c.From = api.OpDelete, path, name, "", true, ""
	}
	switch last := r.n == p.last; {
	case p.open || p.before && p.after:
		switch {
		case is && (!was && r.was != "" || c.Kind == api.OpMove && v.lapsed(c.Seq, r)):
			c.Kind, c.From = api.OpRestore, ""
		case was && !is && r.after != "":
			leaves(r.was)
		case !was && !is:
			return c, false
		}
	case p.there && r.n == p.at:
		by := c.Entry.Actor
		c.Entry = p.old
		leaves(p.was)
		c.Entry.Rev, c.Entry.Actor = c.Seq, by
	case p.after && last && is:
		switch c.From = ""; {
		case p.known, c.Entry.Kind == api.Folder: // a new one can bring others along
			c.Kind = api.OpRestore
		default:
			c.Kind = api.OpPut
		}
	default:
		return c, false
	}
	c.Entry = v.veil(c.Entry)
	return c, true
}

// part is what one commit did to one entry, for one caller.
type part struct {
	known, before, after bool
	there                bool // before, and not only in the trash
	open                 bool // it never was where the caller sees nothing
	was                  string
	old                  api.Entry
	at                   int // which row tells that it left
	last                 int
	rows                 []record
}

type partOf struct {
	seq int64
	id  string
}

func (v *view) part(seq int64, id string) *part {
	if p := v.parts[partOf{seq, id}]; p != nil {
		return p
	}
	if v.parts == nil {
		v.parts = map[partOf]*part{}
	}
	p := &part{at: math.MaxInt}
	v.parts[partOf{seq, id}] = p
	for _, r := range v.m.log {
		if r.change.Seq == seq && r.change.Entry.ID == id {
			p.rows, p.last = append(p.rows, r), r.n
		}
	}
	old, is := v.m.at(seq-1), v.m.at(seq)
	n, known := old.nodes[id]
	p.known, p.old, p.was = known, n.entry, old.last(id)
	_, alive := old.path(id)
	p.before = v.knew(old, id)
	p.there = p.before && alive
	path, alive := is.path(id)
	p.after = alive && v.sees(path)
	p.open = (p.before || !known) && v.sees(is.last(id))
	for _, r := range p.rows {
		p.open = p.open && (r.was == "" || v.sees(r.was)) && (r.after == "" || v.sees(r.after))
	}
	for _, r := range p.rows { // not in a folder that was here only for a moment
		p.open = p.open && !v.strange(seq, r.n, r.from) && !v.strange(seq, r.n, r.into)
	}
	for i, r := range p.rows {
		inside := v.within(seq, r.n, r.was, r.from) || v.within(seq, r.n, r.after, r.into)
		if n.entry.Kind == api.File && i == 0 && v.within(seq, r.n, r.was, r.from) || n.entry.Kind == api.Folder && inside {
			p.at = r.n
		}
	}
	return p
}

// lapsed reports whether an entry leaves a folder of which the caller does not
// know what is in it, as the commit took it away or brought it back before.
func (v *view) lapsed(seq int64, r record) bool {
	for id := range r.from {
		p := v.part(seq, id)
		for _, o := range p.rows {
			if o.n >= r.n || o.change.Entry.Kind != api.Folder {
				continue
			}
			was, is := v.within(seq, o.n, o.was, o.from), v.within(seq, o.n, o.after, o.into)
			if o.was != "" && !was || o.after != "" && !is || o.change.Kind == api.OpRestore || v.lapsed(seq, o) {
				return true
			}
		}
	}
	return false
}

func (v *view) within(seq int64, n int, path string, through map[string]string) bool {
	return path != "" && v.sees(path) && !v.strange(seq, n, through)
}

// strange reports whether the caller does not know a folder though it is inside:
// it is there only for a moment, they were told before that it is gone, or are
// told later that it came.
func (v *view) strange(seq int64, n int, folders map[string]string) bool {
	for id, path := range folders {
		p := v.part(seq, id)
		if !v.sees(path) || len(p.rows) == 0 || p.open || p.before && p.after {
			continue
		}
		if !p.before && (!p.after || n < p.last) || p.there && n > p.at {
			return true
		}
	}
	return false
}

// knew reports whether the caller sees an entry in a tree, or saw it until it
// went away. What came and went in one commit they never saw.
func (v *view) knew(t *tree, id string) bool {
	p := t.last(id)
	if v.grant.Prefix == "" || p == "" || !v.sees(p) {
		return p != "" && v.grant.Prefix == ""
	}
	if _, alive := t.path(id); alive {
		return true
	}
	way := []string{id}
	for !t.nodes[id].entry.Deleted {
		id = t.nodes[id].entry.Parent
		way = append(way, id)
	}
	died := t.nodes[id].entry.Rev
	return died > v.m.seq || !slices.ContainsFunc(way, func(id string) bool { // a commit that runs has no log yet
		return t.nodes[id].entry.Rev == died && !v.part(died, id).open
	})
}

// hidden reports whether a commit also changed something this caller cannot
// see. Its message may tell what.
func (v *view) hidden(seq int64) bool {
	return slices.ContainsFunc(v.m.log, func(r record) bool {
		_, seen := v.shown(r)
		return !seen && r.change.Seq == seq
	})
}

func (v *view) quiet(changes []api.Change) {
	for i, c := range changes {
		changes[i].Steers = rules.Marked(c)
		if v.hidden(c.Seq) {
			changes[i].Message, changes[i].Past = "", nil
		}
	}
}

func (v *view) Changes(_ context.Context, after int64, limit int) (api.ChangePage, error) {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	page := api.ChangePage{Changes: []api.Change{}, Next: max(after, v.m.seq), Snapshot: v.snapshot()}
	for _, r := range v.m.log {
		c, ok := v.shown(r)
		if !ok || c.Seq <= after {
			continue
		}
		if n := len(page.Changes); n >= pageLimit(limit) && page.Changes[n-1].Seq != c.Seq {
			page.Next, page.More = page.Changes[n-1].Seq, true
			break
		}
		page.Changes = append(page.Changes, c)
	}
	v.quiet(page.Changes)
	return page, nil
}

func (v *view) Watch(ctx context.Context, after int64) (<-chan int64, error) {
	out := make(chan int64)
	go func() {
		defer close(out)
		for {
			v.m.mu.Lock()
			seq, changed := v.m.seq, v.m.changed
			v.m.mu.Unlock()
			if seq > after {
				select {
				case out <- seq:
					after = seq
				case <-ctx.Done():
					return
				}
				continue
			}
			select {
			case <-changed:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

func (v *view) History(_ context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	if opt.Path != "" {
		p, err := names.Clean(opt.Path)
		if err != nil {
			return api.ChangePage{}, err
		}
		opt.Path = p
	}
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	page := api.ChangePage{Changes: []api.Change{}, WriterHints: opt.ForStale, RestoreHints: opt.ForStale}
	var checked int64
	var reads bool
	for i, r := range slices.Backward(v.m.log) {
		c, ok := v.shown(r)
		switch {
		case !ok, opt.Before > 0 && c.Seq >= opt.Before, opt.Until != nil && c.Time.After(*opt.Until),
			opt.ID != "" && c.Entry.ID != opt.ID,
			opt.User != "" && c.Entry.Actor.User != opt.User, opt.Session != "" && c.Entry.Actor.Session != opt.Session,
			opt.Path != "" && !names.Within(c.Entry.Path, opt.Path) && (c.From == "" || !names.Within(c.From, opt.Path)):
			continue
		}
		if n := len(page.Changes); n >= pageLimit(opt.Limit) && page.Changes[n-1].Seq != c.Seq {
			page.Next, page.More = page.Changes[n-1].Seq, true
			break
		}
		if opt.ForStale && c.Kind == api.OpPut {
			v.putHints(i-r.n, &c)
			if c.Entry.Actor.Kind == api.DeviceToken && c.Entry.Actor.Session == "" {
				if checked != c.Seq {
					in := v.m.commits[c.Seq].Reads
					reads = len(in) > 0 && (v.grant.Prefix == "" || len(v.visible(in)) > 0)
					checked = c.Seq
				}
				c.DeviceReads = reads
			}
		}
		page.Changes = append(page.Changes, c)
	}
	if opt.ForUndo && opt.ID != "" && !v.grant.ReadOnly && len(page.Changes) > 0 {
		c := &page.Changes[0]
		if c.Entry.Kind == api.File && c.PrevRev == 0 && !c.Entry.Deleted && v.m.sharedFiles[opt.ID] == c.Entry.Rev {
			p, live := v.m.at(v.m.seq).path(opt.ID)
			c.SharedCreate = live && v.sees(p)
		}
	}
	v.quiet(page.Changes)
	return page, nil
}

// A path filter can hide an intermediate rewrite or restore. Compare all
// steps of this file that were visible to the caller in this commit.
func (v *view) putHints(start int, c *api.Change) {
	if c.PrevRev == 0 {
		return
	}
	if v.grant.Prefix == "" || v.saw(c.Entry.ID, c.PrevRev) {
		versions := v.m.versions[c.Entry.ID]
		i, ok := slices.BinarySearchFunc(versions, c.PrevRev, func(n node, rev int64) int {
			return cmp.Compare(n.entry.Rev, rev)
		})
		c.SameContent = ok && !versions[i].entry.Deleted && versions[i].entry.CID == c.Entry.CID
	}
	for _, step := range v.m.log[start:] {
		if step.change.Seq != c.Seq {
			break
		}
		if step.change.Entry.ID != c.Entry.ID {
			continue
		}
		if x, ok := v.shown(step); ok && !x.Entry.Deleted {
			c.SameContent = c.SameContent && x.Entry.CID == c.Entry.CID
			c.Restored = c.Restored || x.Kind == api.OpRestore
		}
	}
}

func (v *view) Search(ctx context.Context, opt api.SearchOptions) (api.SearchPage, error) {
	return (*search.Index)(nil).Search(ctx, search.Over(v), opt)
}

func (v *view) Grep(ctx context.Context, opt api.GrepOptions) (api.GrepPage, error) {
	if opt.Count {
		return search.Grep(ctx, search.Over(v), opt)
	}
	pattern := opt.Pattern
	if pattern == "" {
		return api.GrepPage{}, api.Errorf(api.CodeInvalid, "Say what to search for.")
	}
	if opt.Literal {
		pattern = regexp.QuoteMeta(pattern)
	}
	if opt.IgnoreCase {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return api.GrepPage{}, api.Errorf(api.CodeInvalid, "That search pattern is not valid: %v", err)
	}
	if opt.Context < 0 || opt.Context > api.MaxContext {
		return api.GrepPage{}, api.Errorf(api.CodeInvalid, "Context can be 0 to %d lines.", api.MaxContext)
	}
	page := api.GrepPage{Matches: []api.Match{}, Complete: true}
	skipped := 0 // up to the last match
	after, _, _ := strings.Cut(opt.Cursor, "\x00")
	list := api.ListOptions{Folder: opt.Folder, Glob: opt.Glob, Recursive: true}
	for {
		entries, err := v.List(ctx, list)
		if err != nil {
			return api.GrepPage{}, err
		}
		for _, e := range entries.Entries {
			if e.Kind != api.File {
				continue
			}
			data, err := ReadAll(ctx, v, e.ID, e.Rev)
			if err != nil {
				return api.GrepPage{}, err
			}
			if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
				if e.Path > after {
					page.Skipped++
				}
				continue
			}
			if len(data) == 0 {
				continue
			}
			lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			for i, line := range lines {
				line = strings.TrimSuffix(line, "\r")
				key := fmt.Sprintf("%s\x00%09d", e.Path, i+1)
				at := re.FindStringIndex(line)
				if at == nil || opt.Cursor != "" && key <= opt.Cursor {
					continue
				}
				if len(page.Matches) == pageLimit(opt.Limit) {
					last := page.Matches[len(page.Matches)-1]
					page.Cursor, page.Complete, page.Skipped = fmt.Sprintf("%s\x00%09d", last.Path, last.Line), false, skipped
					return page, nil
				}
				match := api.Match{
					Path: e.Path, ID: e.ID, Rev: e.Rev, Line: i + 1,
					Before: around(lines[max(0, i-opt.Context):i]), After: around(lines[i+1 : min(len(lines), i+1+opt.Context)]),
				}
				skipped = page.Skipped
				match.Text, match.Cut = api.CutLine(line, at[0])
				page.Matches = append(page.Matches, match)
			}
		}
		if entries.Cursor == "" {
			return page, nil
		}
		list.Cursor = entries.Cursor
	}
}

func around(lines []string) []string {
	shown := []string{}
	for _, line := range lines {
		line, _ = api.CutLine(strings.TrimSuffix(line, "\r"), 0)
		shown = append(shown, line)
	}
	return shown
}

// ReadAll reads a whole file revision and checks it against its manifest.
func ReadAll(ctx context.Context, d api.Drive, id string, rev int64) ([]byte, error) {
	m, err := d.Manifest(ctx, id, rev)
	if err != nil {
		return nil, err
	}
	all := []byte{}
	for _, hash := range m.Blocks {
		r, err := d.ReadBlock(ctx, hash, 0, -1)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			return nil, err
		}
		if api.HashBlock(data) != hash {
			return nil, fmt.Errorf("block %s came back changed", hash)
		}
		all = append(all, data...)
	}
	if int64(len(all)) != m.Entry.Size || api.ContentID(m.Entry.Size, m.Blocks) != m.Entry.CID {
		return nil, fmt.Errorf("content of %s does not match its entry", m.Entry.Path)
	}
	return all, nil
}

// into refuses a place that is not in the folder that an op names.
func (c *commit) into(op api.Op, to string) error {
	id := api.RootID
	if path, _ := names.Split(to); path != "" {
		folder, _ := c.tree.find(path)
		id = folder.entry.ID
	}
	if op.Folder != "" && op.Folder != id {
		return api.Errorf(api.CodeStale, "The folder was renamed, moved or deleted. Look at the drive again.")
	}
	return nil
}
