// Package vfs is the file system behind a mount: the drive's files, kept
// current from the change feed, with every local change on disk here before it
// is answered and on the server soon after.
package vfs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount/blocks"
	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/localdir"
	"github.com/bonito-labs/drive/internal/names"
)

// Server is what a mount needs of a drive.
type Server interface {
	Info(ctx context.Context) (api.DriveInfo, error)
	List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error)
	Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error)
	ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error)
	MissingBlocks(ctx context.Context, hashes []string) ([]string, error)
	PutBlock(ctx context.Context, hash string, data []byte) error
	Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error)
	Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error)
	Watch(ctx context.Context, after int64) (<-chan int64, error)
	Holds(ctx context.Context) ([]api.Hold, error)
	SettleHold(ctx context.Context, id string, approve bool, mark string) (api.HoldResult, error)
}

// Options says what to show and where to keep it.
type Options struct {
	Drive  Server
	Dir    string               // private folder for unsent changes, cached content and local-only files
	Cache  int64                // bytes of content to keep on this disk; 0 means 10 GiB
	Own    func(api.Actor) bool // says whether someone at this computer made a change
	Notify func(fsys.Event)
	Log    func(format string, args ...any)

	Session    string   // for new changes only, never a default for the journal
	AppendLogs []string // paths below the mount with independent, distinct records
}

// FS is one drive as a file system.
type FS struct {
	drive   Server
	opt     Options
	journal *journal
	cache   *blocks.Cache
	files   *files
	local   *localdir.FS
	lock    *os.File

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	wake   chan struct{} // for the pusher
	edits  chan struct{} // for the pusher, when only the nodes in recent changed
	prod   chan struct{} // for the follower

	// Held while a commit is on its way and its answer or a page of changes is
	// applied, so that the answer always comes before the news of it.
	order sync.Mutex

	mu       sync.Mutex
	nodes    map[fsys.Ino]*node
	byID     map[string]*node
	alias    map[fsys.Ino]fsys.Ino // files that got a new number, see latest
	leaving  int                   // files that still have their local-only name, see bringIn
	owner    map[fsys.Ino]*node    // folders by their place for local-only names
	root     *node
	next     fsys.Ino
	prefix   string // folder of the drive that is the root
	info     api.DriveInfo
	seq      int64 // changes applied
	acked    int64 // last commit of ours
	dirty    map[fsys.Ino]*node
	recent   map[fsys.Ino]*node // changed since the pusher looked
	look     time.Time          // until then nothing else can go, zero if a change to one can free another
	room     room
	heads    map[fsys.Ino]*node // files named HEAD, see repository
	shadows  map[fsys.Ino]*node // entries whose place is taken by something not sent yet
	late     map[fsys.Ino]*node // nodes with newer content that a reader is not done with
	orphans  map[fsys.Ino]*node
	dead     map[fsys.Ino]*node // deleted, with news about them still on its way
	hollow   map[fsys.Ino]*node // folders deleted on the server that may have nothing left in them
	vacated  map[place]vacancy
	left     map[place]departure // files that were under a name a moment ago
	events   []fsys.Event
	deleted  time.Time // last delete here
	deleting time.Time // first of the deletes that follow each other closely
	relist   bool
	line     line
	held     []Held
	rest     time.Time     // the pusher does nothing before, after a failure that has another cause than the network
	pause    time.Duration // how long it rests
	alone    time.Time     // until then changes go out one by one, see refused
	flight   *unanswered   // the last commit, until its answer is applied
	lanes    [32]lane      // of uploads, by the size of what is left to send
	current  atomic.Bool   // no news was missed: it caught up after the last time that a call failed
	host     string        // names conflict copies made here
	changed  chan struct{} // closed when the state moves

	withdrawals []*heldSave // obsolete single-file saves awaiting an exact answer

	manifestMu sync.Mutex
	manifests  map[string][]string

	failedMu sync.Mutex
	failed   map[string]failure // blocks

	walk walk

	fetched, fetchedBytes atomic.Int64
}

type place struct {
	dir  fsys.Ino
	name string
}

type departure struct {
	cid string // contents shown at this name before the move
	ino fsys.Ino
	at  time.Time
}

type vacancy struct {
	id   string
	at   time.Time
	held bool // its delete waits for a person
}

const defaultCache = 10 << 30

// ErrBusy means that another process has this folder open.
var ErrBusy = errors.New("This drive is already mounted by another process.")

// Open loads what an earlier run left and lists the drive if it has to. After
// the first time it also works without the server.
func Open(ctx context.Context, opt Options) (*FS, error) {
	if len(opt.Session) > 200 || strings.ContainsFunc(opt.Session, unicode.IsControl) {
		return nil, api.Errorf(api.CodeInvalid, "Bonito-Session can be at most 200 bytes, without control characters.")
	}
	if opt.Cache <= 0 {
		opt.Cache = defaultCache
	}
	if opt.Log == nil {
		opt.Log = func(string, ...any) {}
	}
	if opt.Own == nil {
		opt.Own = func(api.Actor) bool { return false }
	}
	if opt.Notify == nil {
		opt.Notify = func(fsys.Event) {}
	}
	for _, sub := range []string{"", "data", "local"} {
		if err := os.MkdirAll(filepath.Join(opt.Dir, sub), 0o700); err != nil {
			return nil, err
		}
	}
	lock, err := lockFile(filepath.Join(opt.Dir, "lock"))
	if err != nil {
		return nil, ErrBusy
	}
	f := &FS{
		drive: opt.Drive, opt: opt, lock: lock, files: newFiles(filepath.Join(opt.Dir, "data")),
		wake: make(chan struct{}, 1), edits: make(chan struct{}, 1), prod: make(chan struct{}, 1), changed: make(chan struct{}),
		failed: map[string]failure{}, nodes: map[fsys.Ino]*node{}, byID: map[string]*node{}, alias: map[fsys.Ino]fsys.Ino{}, owner: map[fsys.Ino]*node{},
		dirty: map[fsys.Ino]*node{}, recent: map[fsys.Ino]*node{}, shadows: map[fsys.Ino]*node{}, heads: map[fsys.Ino]*node{}, late: map[fsys.Ino]*node{}, orphans: map[fsys.Ino]*node{}, dead: map[fsys.Ino]*node{}, hollow: map[fsys.Ino]*node{},
		vacated: map[place]vacancy{}, left: map[place]departure{}, manifests: map[string][]string{},
	}
	host, _ := os.Hostname()
	host, _, _ = strings.Cut(host, ".")
	f.host = cmp.Or(host, "this computer")
	f.ctx, f.cancel = context.WithCancel(context.Background())
	if err := f.start(ctx); err != nil {
		f.shut()
		return nil, err
	}
	return f, nil
}

func (f *FS) start(ctx context.Context) (err error) {
	if f.journal, err = openJournal(f.opt.Dir, &f.mu); err != nil {
		return err
	}
	if f.cache, err = blocks.Open(filepath.Join(f.opt.Dir, "blocks"), f.opt.Cache); err != nil {
		return err
	}
	if f.local, err = localdir.New(filepath.Join(f.opt.Dir, "local")); err != nil {
		return err
	}
	f.room.stat = f.local.Statfs
	meta, err := f.journal.load(f.restore)
	if err != nil {
		return err
	}
	if f.root == nil {
		if err := f.first(ctx); err != nil {
			return err
		}
	} else {
		f.prefix = meta["prefix"]
		f.info = api.DriveInfo{ID: meta["drive"], Name: meta["name"], Epoch: meta["epoch"], Prefix: f.prefix, Write: meta["write"] != "false"}
		f.info.Limits.MaxFileSize, _ = strconv.ParseInt(meta["max_file"], 10, 64)
		f.seq, _ = strconv.ParseInt(meta["seq"], 10, 64)
		f.relist = meta["relist"] == "true"
		f.flight = loadUnanswered(meta)
		f.loadWithdrawals(meta)
		if err := f.link(ctx); err != nil {
			return err
		}
	}
	f.tidy()
	f.wg.Add(3)
	go f.follow()
	go f.push()
	go f.keepHouse()
	return nil
}

// restore takes one node back from the journal.
func (f *FS) restore(r rec) error {
	n := &node{rec: r, read: r.Rev}
	if m := r.Merged; m != nil {
		if r.Dirty && r.Base == m.Rev || !r.Dirty && time.Since(stamp(m.Swapped)) < raceWindow {
			n.fused = &fused{m.Rev, m.CID, m.BaseSize, m.Edit}
			if !r.Dirty {
				n.read, n.swapped = m.Rev, stamp(m.Swapped)
			}
		} else {
			n.Merged = nil
		}
	}
	if r.UnreadAt != 0 && r.Dirty {
		n.read, n.swapped = unread, stamp(r.UnreadAt)
	}
	if r.Folder {
		n.children = map[string]*node{}
	}
	f.nodes[r.Ino] = n
	f.next = max(f.next, r.Ino)
	if r.Ino == fsys.Root {
		f.root = n
	}
	if r.ID != "" {
		f.byID[r.ID] = n
	}
	if r.Dead != 0 {
		f.dead[r.Ino] = n
	}
	return nil
}

// link puts the nodes of the journal in their folders and opens their local bytes.
func (f *FS) link(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	for _, n := range f.nodes {
		if n.Ino == fsys.Root {
			continue
		}
		p := f.nodes[n.Parent]
		switch {
		case n.Parent != 0 && p != nil && p.children != nil && p.children[fold(n.Name)] == nil:
			p.children[fold(n.Name)] = n
			if fold(n.Name) == headKey {
				f.heads[n.Ino] = n
			}
		case n.Parent != 0 || !n.Gone && n.Dead == 0:
			n.Parent = 0
			f.shadows[n.Ino] = n
		}
		if n.File != "" {
			if err := f.loadData(ctx, n); err != nil {
				return err
			}
		}
		// A reader may have delayed showing a change the journal already
		// counted. No read survives a restart, but unsent writes do.
		if n.shown() && !n.Folder && !n.Dirty && n.ID != "" && (n.CID != n.RCID || n.exec() != n.RExec) {
			if n.CID != n.RCID {
				f.dropData(n)
			}
			n.show(now)
			f.save(n)
		}
		if f.isDirty(n) {
			n.since, n.moved, n.wrote, n.signal = now, now, now, now
			f.dirty[n.Ino] = n
		}
	}
	for _, n := range f.nodes {
		if n.Again != "" {
			f.heldAs(n.Again, now)
		}
		if len(n.Torn) > 0 {
			n.problem = tornWords
		}
		switch {
		case n.Hold == "":
		case n.Gone:
			f.heldAs(n.Hold, now).add(f, n, now)
		case n.Hold == saidNo:
			n.problem = saidNoWords
		case n.Hold == keptAfterDelete:
			n.problem = n.deletedMessage()
		default:
			n.problem = "A person has to approve this change: bonito approve " + n.Hold
		}
	}
	f.countHeld()
	f.placeShadows()
	return nil
}

func (f *FS) loadData(ctx context.Context, n *node) error {
	path := f.files.path(n.File)
	info, err := os.Stat(path)
	if err == nil && links(info) > 1 {
		// A crash left the file its local-only name, see bringIn.
		if err := copyFile(path, path+"+", true); err != nil {
			return err
		}
		if err := os.Rename(path+"+", path); err != nil {
			return err
		}
	}
	if err != nil {
		if n.Dirty {
			return fmt.Errorf("The unsent content of %s is missing from %s: %w", n.Name, f.files.dir, err)
		}
		n.File, n.Under, n.Here = "", "", nil
		return nil
	}
	d := &data{
		name: n.File, size: info.Size(), unsynced: true, used: info.ModTime(),
		underCID: n.Under, underSrc: n.UnderSrc, underRev: n.UnderRev, underSize: n.UnderSize,
	}
	if n.UnderCut > 0 {
		under, err := f.manifest(ctx, n.Under, n.UnderSrc, n.UnderRev, n.UnderSize)
		if err != nil {
			if !n.Dirty {
				return nil
			}
			under = make([]string, n.UnderCut)
		}
		d.under = under[:min(len(under), n.UnderCut)]
	}
	d.load(n.Here, n.Parts)
	n.data = d
	if n.Dirty {
		if len(n.Torn) == 0 && info.Mode().Perm() == cutMode {
			n.Torn = []span{{0, max(1, info.Size())}}
		}
		n.MTime = max(n.MTime, info.ModTime().UnixNano())
	}
	return nil
}

// tidy removes local bytes that nothing refers to.
func (f *FS) tidy() {
	used := map[string]bool{}
	for _, n := range f.nodes {
		used[n.File] = true
	}
	left, _ := os.ReadDir(f.files.dir)
	for _, e := range left {
		if !used[e.Name()] {
			os.Remove(f.files.path(e.Name()))
		}
	}
}

func (f *FS) shut() error {
	f.cancel()
	f.wg.Wait()
	var err error
	if f.journal != nil {
		err = f.journal.close()
	}
	if f.cache != nil {
		err = errors.Join(err, f.cache.Close())
	}
	if f.local != nil {
		err = errors.Join(err, f.local.Close())
	}
	f.files.close()
	f.lock.Close()
	return err
}

// Close stops. What was not sent stays on disk and goes out after the next Open.
func (f *FS) Close() error {
	f.mu.Lock()
	now := time.Now()
	for _, n := range f.nodes {
		if n.Reuse != nil {
			f.confirmReuse(n, now)
		}
	}
	for _, n := range f.dirty {
		f.save(n)
	}
	f.mu.Unlock()
	return f.shut()
}

// Drive describes the drive as last seen.
func (f *FS) Drive() api.DriveInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.info
}

func (f *FS) newNode(r rec) *node {
	f.next++
	r.Ino = f.next
	n := &node{rec: r}
	if r.Folder {
		n.children = map[string]*node{}
	}
	f.nodes[r.Ino] = n
	return n
}

func (f *FS) save(n *node) {
	if d := n.data; d != nil {
		n.File, n.Here, n.Parts = d.name, d.bitmap(), d.parts()
		n.Under, n.UnderSrc, n.UnderRev, n.UnderCut, n.UnderSize = d.underCID, d.underSrc, d.underRev, len(d.under), d.underSize
	} else {
		n.File, n.Here, n.Parts, n.Under, n.UnderSize, n.UnderCut = "", nil, nil, "", 0, 0
	}
	n.UnreadAt = 0
	if n.Dirty && n.read == unread {
		n.UnreadAt = n.swapped.UnixNano()
	}
	n.Merged = nil
	if m := n.fused; m != nil && n.known(time.Now()) == m.rev {
		n.Merged = &mergedEdit{Rev: m.rev, CID: m.cid, BaseSize: m.baseSize, Edit: m.edit, Swapped: n.swapped.UnixNano()}
	}
	n.news = false
	f.journal.put(&n.rec)
}

// forget removes every trace of a node.
func (f *FS) forget(n *node) {
	delete(f.nodes, n.Ino)
	delete(f.dirty, n.Ino)
	delete(f.recent, n.Ino)
	delete(f.shadows, n.Ino)
	delete(f.late, n.Ino)
	delete(f.orphans, n.Ino)
	delete(f.dead, n.Ino)
	delete(f.hollow, n.Ino)
	if n.ID != "" && f.byID[n.ID] == n {
		delete(f.byID, n.ID)
	}
	if n.data != nil {
		f.discard(n.data)
		n.data = nil
	}
	f.journal.drop(uint64(n.Ino))
}

func (f *FS) event(e fsys.Event) { f.events = append(f.events, e) }

// unlock releases f.mu and tells the kernel what changed other than through it.
func (f *FS) unlock() {
	events := f.events
	f.events = nil
	f.mu.Unlock()
	for _, e := range events {
		f.opt.Notify(e)
	}
}

// stir wakes whoever waits for the state to change. The caller holds f.mu.
func (f *FS) stir() {
	close(f.changed)
	f.changed = make(chan struct{})
}

func nudge(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

func (f *FS) attach(n, parent *node, name string, now time.Time) {
	n.Parent, n.Name = parent.Ino, name
	parent.children[fold(name)] = n
	parent.sorted = nil
	parent.MTime = max(now.UnixNano(), parent.MTime+1000)
	parent.touch(now)
	delete(f.shadows, n.Ino)
	delete(f.orphans, n.Ino)
	f.laid(parent, fold(name), now)
}

func (f *FS) unhook(n *node, now time.Time) {
	p := f.nodes[n.Parent]
	n.Parent = 0
	if p == nil {
		return
	}
	if key := fold(n.Name); p.children[key] == n {
		delete(p.children, key)
		if !n.Folder {
			f.left[place{p.Ino, key}] = departure{ino: n.Ino, at: now}
		}
		f.laid(p, key, now)
	}
	p.sorted = nil
	p.MTime = max(now.UnixNano(), p.MTime+1000)
	p.touch(now)
	if p.Quiet {
		f.hollow[p.Ino] = p
	}
}

// Path is where a file is below the root, or false when it is not shown, and when
// a program last looked at it, zero for a folder.
func (f *FS) Path(ino fsys.Ino) (path string, asked time.Time, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.nodes[ino]
	if n == nil || n != f.root && !f.reachable(n) {
		return "", asked, false
	}
	if !n.Folder {
		asked = n.asked
	}
	return strings.TrimPrefix(strings.TrimPrefix(f.path(n), f.prefix), "/"), asked, true
}

// path is where a node is shown, as a path of the drive.
func (f *FS) path(n *node) string {
	p := ""
	for n != nil && n != f.root {
		if p == "" {
			p = n.Name
		} else {
			p = n.Name + "/" + p
		}
		n = f.nodes[n.Parent]
	}
	switch {
	case p == "":
		return f.prefix
	case f.prefix == "":
		return p
	}
	return f.prefix + "/" + p
}

// placed says whether the server has the node where it is shown.
func (f *FS) placed(n *node) bool {
	p := f.nodes[n.Parent]
	return n.ID != "" && p != nil && p.ID == n.RParent && n.Name == n.RName
}

func (f *FS) isDirty(n *node) bool {
	switch {
	case n == f.root, n.Private && n.ID == "", n.Dead != 0:
		return false
	case n.Gone:
		return true
	case !n.shown():
		// It waits for a place here, but what was written to it does not have to.
		return n.ID != "" && !n.Folder && (n.Dirty || n.Lost)
	case n.Folder && n.ID == "":
		return !n.Quiet
	}
	return n.Dirty || n.Lost || !f.placed(n)
}

// author keeps an edit that combines unsent work from different sessions
// out of either session's undo.
func (f *FS) author(previous string, pending bool) string {
	if pending && previous != f.opt.Session {
		return ""
	}
	return f.opt.Session
}

// mark notes that a node may have something to send, and saves it.
func (f *FS) mark(n *node, now time.Time) {
	f.markChange(n, now, false)
}

// A change elsewhere can move or replace the entry underneath a local edit.
// Keep its approval state until the writer saves again or the decision arrives.
func (f *FS) markNews(n *node, now time.Time) {
	keep := localDecision(n.Hold) && (n.Dirty || n.shown() && !f.placed(n)) ||
		n.Dirty && f.heldSave(n) != nil
	f.markChange(n, now, keep)
}

func (f *FS) markChange(n *node, now time.Time, keepHold bool) {
	if f.nodes[n.Ino] != n {
		return // forgotten
	}
	if !n.Gone {
		n.WithdrawPath, n.RemovedAt = "", ""
		if !n.Dirty && n.ID != "" {
			n.Session = ""
		}
		if f.placed(n) {
			n.MoveSession = ""
		}
		n.Back = false
		// Changing the contents does not change the request to move this entry.
		if m := n.Move; m != nil && m.Hold == n.Hold && n.shown() && !f.placed(n) && f.path(n) == m.Path {
			keepHold = true
		}
		if keepHold {
			if h := f.heldSave(n); h != nil {
				n.ruled = h.withdrawal() // a later save supersedes it even after a restart
			}
		} else if n.Hold != "" {
			n.Hold, n.problem, n.Move = "", "", nil
		}
	}
	if f.isDirty(n) {
		if _, ok := f.dirty[n.Ino]; !ok {
			n.since = now
		}
		f.dirty[n.Ino] = n
	} else {
		delete(f.dirty, n.Ino)
		n.problem, n.failures, n.sentFile, n.Edit, n.Move = "", 0, sentFile{}, nil, nil
	}
	f.save(n)
	f.changedHere(n)
}

// changedHere makes the pusher find out when n may go. The caller holds f.mu.
func (f *FS) changedHere(n *node) {
	f.recent[n.Ino] = n
	nudge(f.edits)
}

// localName says whether a name stays on this machine: the ones the drive
// leaves out, and those it cannot hold, like the Icon file of the Finder.
func localName(name string) bool {
	for _, r := range name {
		if unicode.IsControl(r) {
			return true
		}
	}
	return names.Local(name)
}

// clutter is what the system puts in folders by itself.
func clutter(name string) bool {
	switch fold(name) {
	case ".ds_store", "thumbs.db", "desktop.ini", ".apdisk", "icon\r":
		return true
	}
	return len(name) > 2 && name[:2] == "._"
}

func (f *FS) readOnly() bool { return !f.info.Write }
