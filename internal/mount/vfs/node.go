package vfs

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/names"
)

// A put may have reached the server without an answer. Older journals keep
// only the content ID, which cannot tell two identical saves apart.
type sentFile struct {
	Sent     string    `json:"q,omitempty"`
	SentTime time.Time `json:"qt,omitzero"`
	SentBy   string    `json:"qs,omitempty"` // session of the put
}

// rec is what the journal keeps of a node.
type rec struct {
	Ino     fsys.Ino `json:"i"`
	Parent  fsys.Ino `json:"p,omitempty"` // 0 when it is not shown anywhere
	Name    string   `json:"n,omitempty"`
	Folder  bool     `json:"d,omitempty"`
	Mode    uint32   `json:"m"`
	MTime   int64    `json:"t"`
	Changed int64    `json:"ct"`

	// The content shown where there are no local bytes: revision Rev of entry Src.
	CID  string `json:"c,omitempty"`
	Size int64  `json:"s,omitempty"`
	Src  string `json:"src,omitempty"`
	Rev  int64  `json:"r,omitempty"`

	// The entry as the server has it. No ID means that the server has none.
	ID      string `json:"id,omitempty"`
	RParent string `json:"rp,omitempty"`
	RName   string `json:"rn,omitempty"`
	RCID    string `json:"rc,omitempty"`
	RSize   int64  `json:"rs,omitempty"`
	RRev    int64  `json:"rr,omitempty"`
	RTime   int64  `json:"rt,omitempty"`
	RExec   bool   `json:"rx,omitempty"`
	CopyOf  string `json:"co,omitempty"`

	Dirty   bool   `json:"x,omitempty"`  // content or exec bit still has to go to the server
	Base    int64  `json:"b,omitempty"`  // revision that content was made from
	Gone    bool   `json:"g,omitempty"`  // deleted here, and the server does not know yet
	Each    bool   `json:"e,omitempty"`  // delete what is in it one by one
	Dead    int64  `json:"z,omitempty"`  // deleted on the server by this seq: ignore older news about it
	Lost    bool   `json:"l,omitempty"`  // deleted on the server while there were changes here
	Quiet   bool   `json:"k,omitempty"`  // a folder that goes to the server only with a file in it
	Private bool   `json:"v,omitempty"`  // took a name that never leaves this machine
	Aside   bool   `json:"as,omitempty"` // has a name in between on the server, see plan
	Hold    string `json:"ho,omitempty"` // the held delete that this one is part of
	Back    bool   `json:"hb,omitempty"` // shows up again while its delete waits
	Again   string `json:"ag,omitempty"` // the held delete that this was in, before it was made again here

	Create *heldSave `json:"held_create,omitempty"`
	Edit   *heldSave `json:"held_edit,omitempty"` // last held put to an existing entry
	Move   *heldSave `json:"held_move,omitempty"`

	// A local rename may still be on its way when the new name is
	// removed. Its arrival still permits the delete at that name.
	RemovedAt string `json:"removed_at,omitempty"`

	// A create withdrawn before its answer arrived may only be taken
	// back at the place that was originally asked for.
	WithdrawPath string      `json:"withdraw_path,omitempty"`
	MoveFrom     *moveSource `json:"move_from,omitempty"` // recovered create, until the move lands

	// A file can have content and a move waiting from different sessions.
	// Empty means unknown, including records from before sessions were saved.
	Session     string `json:"session,omitempty"`
	MoveSession string `json:"move_session,omitempty"`

	UnreadAt int64       `json:"ua,omitempty"` // when an unsent edit came under a name nobody here has read
	Merged   *mergedEdit `json:"me,omitempty"`

	Reuse *nameReuse `json:"reuse,omitempty"` // a recent move observed here before this file was made

	Torn []span `json:"to,omitempty"` // what a program wrote and could not be kept, see tear

	sentFile

	Mine  int64    `json:"mi,omitempty"` // when the entry was made here, if only this computer wrote it
	Keeps fsys.Ino `json:"kp,omitempty"` // delete once this file, which was the entry, has its content here

	// Local bytes, over content Under where Here has no bit for a block.
	File      string         `json:"f,omitempty"`
	Under     string         `json:"u,omitempty"`
	UnderSize int64          `json:"us,omitempty"`
	UnderCut  int            `json:"uk,omitempty"` // how many blocks of it still count
	UnderSrc  string         `json:"uc,omitempty"`
	UnderRev  int64          `json:"ur,omitempty"`
	Here      []byte         `json:"h,omitempty"`
	Parts     map[int][]span `json:"pt,omitempty"`
}

type node struct {
	rec
	children map[string]*node // by folded name
	sorted   []*node          // children by ino, nil when it has to be made again
	sub      fsys.Ino         // folder that holds the local-only names in this one

	io   sync.RWMutex // held around reads and writes of local bytes, taken before FS.mu
	data *data

	gen     uint64    // counts changes of content
	asked   time.Time // when a program last looked at the file
	came    time.Time // when content last replaced other content
	old     *view     // what programs know, if they did not look since then
	oldAttr fsys.Attr // and its attributes
	oldTime int64     // the time that content had
	news    bool      // the record on disk does not say yet that there are local bytes or changes
	opens   int
	writers int
	tracked bool // opens and releases are known

	since    time.Time // when it became dirty
	moved    time.Time // last change of place
	landed   bool      // news from elsewhere gave it this place
	wrote    time.Time
	pushed   time.Time          // when the server last took content
	ruled    *api.CommitRequest // conditional withdrawal for the last rule hold
	tornAt   time.Time
	signal   time.Time     // last sign that a program finished saving
	gap      time.Duration // longest pause between writes
	blank    bool          // made or emptied, with nothing written since
	last     time.Time     // last use, for what is no longer shown
	pulled   place         // where it was when someone elsewhere deleted it
	detached bool          // the approved copy has its own writer, revive this handle on any edit
	uploads  bool
	queued   bool // waits for its turn to upload
	prep     *prepared
	problem  string
	retry    time.Time
	failures int

	// The revision that programs here last read or wrote, and when newer content took its place.
	// It is unread when what they saw under this name became another file.
	read    int64
	swapped time.Time

	// Where the content ended before newer content came that no program here has
	// read, and how the writes of one that goes on from there are moved.
	ends []int64
	slip slip

	fused *fused // the last edit from here, if the server merged it

	readers  int       // reads that are not answered yet
	answered time.Time // when the last of them was

	readAt  time.Time
	readEnd int64
	run     int64 // bytes read in sequence
	atEnd   bool
	waiting time.Time // since when newer content waits for a reader to finish
}

// mergedEdit keeps the editor's version and the original start of the
// race window. Restarting the mount must not give a stale edit more time.
type mergedEdit struct {
	Rev      int64  `json:"r"`
	CID      string `json:"c"`
	BaseSize int64  `json:"b,omitempty"`
	Edit     []byte `json:"e"`
	Swapped  int64  `json:"s,omitempty"`
}

// fused is an edit that the server merged, and the content it was made from.
type fused struct {
	rev      int64
	cid      string
	baseSize int64
	edit     []byte
}

// slip moves a write at next by some bytes.
type slip struct {
	next, by int64
	at       time.Time
}

func (n *node) shown() bool { return n.Parent != 0 }

// listed is what is in a folder, in the order it is listed.
func (n *node) listed() []*node {
	if n.sorted == nil {
		n.sorted = make([]*node, 0, len(n.children))
		for _, c := range n.children {
			n.sorted = append(n.sorted, c)
		}
		slices.SortFunc(n.sorted, func(a, b *node) int { return cmp.Compare(a.Ino, b.Ino) })
	}
	return n.sorted
}

// position is where ino is in listed, or would be.
func (n *node) position(ino fsys.Ino) int {
	i, _ := slices.BinarySearchFunc(n.listed(), ino, func(c *node, ino fsys.Ino) int { return cmp.Compare(c.Ino, ino) })
	return i
}

func (n *node) exec() bool { return n.Mode&0o100 != 0 }

func (n *node) size() int64 {
	if n.data != nil {
		return n.data.size
	}
	return n.Size
}

// toSend is how many bytes the server may still need for the content.
func (n *node) toSend() int64 {
	if n.data == nil {
		return 0
	}
	if !n.io.TryRLock() { // it is being written
		return n.size()
	}
	defer n.io.RUnlock()
	return n.data.unsent()
}

func fold(name string) string {
	for i := 0; i < len(name); i++ {
		if name[i] >= 0x80 {
			return names.Fold(name)
		}
	}
	return strings.ToLower(name)
}

func stamp(ns int64) time.Time { return time.Unix(0, ns) }

// touch moves the change time forward, always.
func (n *node) touch(now time.Time) {
	n.Changed = max(now.UnixNano(), n.Changed+1000)
}

// give is attr for a program that then goes by it.
//
// While the old content is on its way to the kernel, this says how that was. A
// new size would make the kernel show the zeros after the end of the old.
func (n *node) give() fsys.Attr {
	n.asked = time.Now()
	if n.old != nil && n.answering(n.asked) {
		a := n.oldAttr
		a.Mode = n.Mode
		return a
	}
	n.old = nil
	return n.attr()
}

// answering says whether bytes are on their way to the kernel.
func (n *node) answering(now time.Time) bool {
	return n.readers > 0 || now.Sub(n.answered) < readTime
}

func (n *node) attr() fsys.Attr {
	a := fsys.Attr{Ino: n.Ino, Type: fsys.File, Mode: n.Mode, Nlink: 1, Size: n.size(), ModTime: stamp(n.MTime), Changed: stamp(n.Changed), Swapped: n.came}
	a.Used = a.Size
	if n.Folder {
		a.Type, a.Nlink, a.Size, a.Used = fsys.Folder, 2, 4096, 0
	}
	return a
}

// movedElsewhere reports a change of place the mount did not already
// know about when it removed the entry.
func (n *node) movedElsewhere(e api.Entry) bool {
	return (n.RParent != e.Parent || n.RName != e.Name) &&
		(n.RemovedAt == "" || n.RemovedAt != e.Path)
}

// remote takes over what the server says about the entry.
func (n *node) remote(e api.Entry) {
	n.Create = nil
	n.ID, n.RParent, n.RName, n.RCID, n.RSize = e.ID, e.Parent, e.Name, e.CID, e.Size
	n.RRev, n.RTime, n.RExec, n.CopyOf = e.Rev, e.ModTime.UnixNano(), e.Exec, e.CopyOf
	n.Aside = n.Aside && strings.HasPrefix(e.Name, swapName)
}

// show makes the server's content the content of the node.
func (n *node) show(now time.Time) {
	if n.Folder {
		return
	}
	if n.CID != n.RCID && n.Rev != 0 {
		n.swapped = now
	}
	if n.MTime == n.RTime && n.CID != n.RCID {
		n.RTime += 1000 // kernels tell new content by the time
	}
	if n.old == nil {
		n.oldTime = n.MTime
		if !n.Dirty && n.CID != "" && now.Sub(n.asked) < oldTime {
			n.old, n.oldAttr = &view{cid: n.CID, src: n.Src, rev: n.Rev, size: n.Size}, n.attr()
		}
	}
	n.came, n.Torn = now, nil
	n.CID, n.Size, n.Src, n.Rev, n.MTime = n.RCID, n.RSize, n.ID, n.RRev, n.RTime
	n.Mode = n.Mode &^ 0o111
	if n.RExec {
		n.Mode |= n.Mode & 0o444 >> 2
	}
	n.gen++
	n.waiting = time.Time{}
	n.touch(now)
}

// outdate notes where the content ends for programs that will not know of the
// new content at once.
func (n *node) outdate() {
	if n.slip.by != 0 {
		n.ends = append(n.ends, n.slip.next)
	}
	n.ends = append(n.ends, n.size())
	n.ends = n.ends[max(0, len(n.ends)-8):]
	n.slip = slip{}
}

// slide returns where a write belongs. A program that adds to a file goes on
// after the newest content, also when that came in too late for it to know.
func (n *node) slide(off, size int64, now time.Time) int64 {
	end := n.size()
	switch {
	case off == end:
		n.slip = slip{}
	case n.slip.by != 0 && off == n.slip.next:
		n.slip.next, n.slip.at = off+size, now
		return off + n.slip.by
	case slices.Contains(n.ends, off) && now.Sub(n.swapped) < raceWindow:
		n.slip = slip{off + size, end - off, now}
		return end
	}
	return off
}

// away says that some of the content of a file is only on the server.
func (n *node) away() bool {
	return n.size() > 0 && (n.data == nil || slices.ContainsFunc(n.data.blocks, func(b block) bool { return !b.here }))
}

const unread = -1

// slipTime is how long a program that adds to a file may still not know where
// the content ends now, although something read the file.
const slipTime = time.Second

// raceWindow is how long after new content arrived a program that has not read
// it is taken to be overwriting the content it knew before.
const raceWindow = time.Minute

// newTime is how long a file that arrived is taken to be unknown to programs here.
const newTime = 5 * time.Second

// unseen notes that a file took a name just now. A program that found nothing
// there a moment ago does not mean to replace it.
func (n *node) unseen(now time.Time) {
	if until := now.Add(newTime - raceWindow); n.read != unread || n.swapped.Before(until) {
		n.read, n.swapped = unread, until
	}
}

// known is the revision that new content replacing all of this node was made from.
func (n *node) known(now time.Time) int64 {
	switch {
	case n.Dirty:
		return n.Base
	case n.read != 0 && n.read != n.Rev && now.Sub(n.swapped) < raceWindow:
		return max(n.read, 0)
	}
	return n.Rev
}
