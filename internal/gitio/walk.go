package gitio

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// Options say what of a drive's history to write.
type Options struct {
	Part       string            // folder to export; empty is all the caller sees
	Ref        string            // such as refs/heads/main
	After      int64             // the last commit that is already there
	UpTo       int64             // the last commit to write
	From       string            // the parent of the first commit, when After is set
	Info       api.DriveInfo     // the drive at the start of the export
	Have       map[string]string // paths in From to Git blob IDs
	Exec       map[string]bool   // executable paths in From, when known
	ContentIDs map[string]string // local blob IDs to drive content IDs, when checked
	Checked    bool              // From was checked against an unfiltered drive
	WindowsGit bool              // the stream goes straight to Git for Windows
	Progress   func(commits int, seq int64)
}

// Stats say what was written and what could not be.
type Stats struct {
	Commits          int
	EmptyFolders     int      // folders without a file now, which git has no way to keep
	Unreadable       []string // versions that this access may not read
	Missing          []string // unreadable files absent from the requested snapshot
	GitNames         []string // files that git does not allow under their name
	MissingDriveName bool     // a drive-like path is absent from the last tree
	Early            int      // commits from before 1970, where the dates of git begin
}

type node struct {
	id     string
	name   string
	parent *node
	kids   map[string]*node // nil for a file
	rev    int64
	size   int64
	cid    string
	exec   bool
	inGit  bool // the tree in git has this file at this path
	gone   bool
}

type walker struct {
	d     api.Drive
	out   *Writer
	opt   Options
	root  *node
	ids   map[string]*node
	marks map[string]int // by content
	mark  int
	have  map[string]string // by content, blobs that git already has
	page  []api.Change      // the page at hand, in the order that git gets its files
	ahead map[string][]byte // by content, small files got together; nil for one to read alone
	room  int64             // the most bytes in ahead
	stats Stats

	// of the commit at hand
	seq     int64
	lines   []Change
	dirty   map[*node]bool
	folders []string // ids of restored folders, whose content has to be listed
	touched bool
	lost    bool // the changes did not fit what was known, so list everything
}

// Export writes the commits of a drive after opt.After up to opt.UpTo.
func Export(ctx context.Context, d api.Drive, out *Writer, opt Options) (Stats, error) {
	if opt.Info.ID == "" {
		info, err := d.Info(ctx)
		if err != nil {
			return Stats{}, err
		}
		opt.Info = info
	}
	w := &walker{d: d, out: out, opt: opt, seq: opt.After, marks: map[string]int{}, have: map[string]string{}}
	// With less access a version can be hidden while another file shows the same
	// content, so there each version has to be asked for.
	if opt.Info.Prefix == "" && opt.Info.Draft == "" {
		w.room = aheadBytes
	}
	check := !opt.Checked || opt.UpTo != opt.Info.Seq
	w.reset()
	if opt.After > 0 {
		if err := w.load(ctx, "", opt.After); err != nil {
			return w.stats, err
		}
		if err := w.resume(ctx); err != nil || opt.UpTo == opt.After {
			return w.stats, err
		}
	}
	from := opt.From
	for after := opt.After; after < opt.UpTo; {
		page, err := d.Changes(ctx, after, api.MaxPage)
		if err != nil {
			return w.stats, err
		}
		if err := w.snapshot(page.Snapshot); err != nil {
			return w.stats, err
		}
		w.page = slices.Clone(page.Changes)
		slices.SortStableFunc(w.page, func(a, b api.Change) int {
			return cmp.Or(cmp.Compare(a.Seq, b.Seq), strings.Compare(a.Entry.Path, b.Entry.Path))
		})
		for changes := page.Changes; len(changes) > 0; {
			n := 1
			for n < len(changes) && changes[n].Seq == changes[0].Seq {
				n++
			}
			if changes[0].Seq > opt.UpTo {
				break
			}
			if changes[0].Seq != w.seq+1 {
				check = true
			}
			wrote, err := w.commit(ctx, changes[:n], from)
			if err != nil {
				return w.stats, err
			}
			if wrote {
				from = ""
			}
			changes = changes[n:]
		}
		if !page.More || page.Next <= after {
			break
		}
		after = page.Next
	}
	// A checked export can advance by the uninterrupted drive log.
	// A filtered view does not have that guarantee.
	if opt.UpTo > 0 && (check || w.seq != opt.UpTo || len(w.stats.Unreadable) > 0 || opt.WindowsGit && len(w.stats.GitNames) > 0) {
		if err := w.verify(ctx); err != nil {
			return w.stats, err
		}
	}
	w.countEmpty(w.root)
	return w.stats, nil
}

func (w *walker) reset() {
	w.root = &node{kids: map[string]*node{}}
	w.ids = map[string]*node{}
}

// rel is where a node is in the tree of git: 1 inside, 0 outside, and -1 when it
// is the exported folder or holds it.
func (w *walker) rel(n *node) (string, int) {
	p := path(n)
	part := w.opt.Part
	switch {
	case part == "" && p != "":
		return p, 1
	case names.Within(part, p) || p == "":
		return "", -1
	case names.Within(p, part):
		return p[len(part)+1:], 1
	}
	return "", 0
}

func path(n *node) string {
	var parts []string
	for ; n != nil && n.parent != nil; n = n.parent {
		parts = append(parts, n.name)
	}
	slices.Reverse(parts)
	return strings.Join(parts, "/")
}

// Git for Windows treats a colon after the first character as a drive.
func (o *Options) driveName(p string) bool {
	if !o.WindowsGit {
		return false
	}
	_, n := utf8.DecodeRuneInString(p)
	return strings.HasPrefix(p[n:], ":")
}

// gitName reports whether git can hold a path.
func (o *Options) gitName(p string) bool {
	if o.driveName(p) {
		return false
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
		// Windows also reads a backslash as the start of another name.
		for name := range strings.SplitSeq(part, `\`) {
			if plain := names.Plain(name); plain == ".git" || plain == "git~1" {
				return false
			}
		}
	}
	return true
}

func (w *walker) find(p string) *node {
	n := w.root
	for part := range strings.SplitSeq(p, "/") {
		if n = n.kids[part]; n == nil {
			return nil
		}
	}
	return n
}

// attach puts a node at a path, making the folders on the way. It reports false
// if something else is there.
func (w *walker) attach(n *node, p string) bool {
	parts := strings.Split(p, "/")
	at := w.root
	for _, part := range parts[:len(parts)-1] {
		next := at.kids[part]
		if next == nil {
			next = &node{name: part, parent: at, kids: map[string]*node{}}
			at.kids[part] = next
		}
		if next.kids == nil {
			return false
		}
		at = next
	}
	name := parts[len(parts)-1]
	if other := at.kids[name]; other != nil && other != n {
		return false
	}
	n.name, n.parent = name, at
	at.kids[name] = n
	return true
}

func detach(n *node) { delete(n.parent.kids, n.name) }

func files(n *node, fn func(*node)) {
	if n.kids == nil {
		fn(n)
		return
	}
	for _, k := range n.kids {
		files(k, fn)
	}
}

func inGit(n *node) bool {
	if n.kids == nil {
		return n.inGit
	}
	for _, k := range n.kids {
		if inGit(k) {
			return true
		}
	}
	return false
}

func (w *walker) drop(n *node) {
	n.gone = true
	if n.id != "" && w.ids[n.id] == n {
		delete(w.ids, n.id)
	}
	for _, k := range n.kids {
		w.drop(k)
	}
}

func (w *walker) set(n *node, e api.Entry) {
	if e.ID != "" {
		n.id = e.ID
		w.ids[e.ID] = n
	}
	n.rev, n.size, n.cid, n.exec = e.Rev, e.Size, e.CID, e.Exec
}

func (w *walker) add(e api.Entry) *node {
	n := &node{}
	if e.Kind == api.Folder {
		n.kids = map[string]*node{}
	}
	if old := w.find(e.Path); old != nil {
		if old.kids != nil && n.kids != nil && (old.id == "" || old.id == e.ID) {
			w.set(old, e)
			return old
		}
		w.lost = true
		return nil
	}
	if !w.attach(n, e.Path) {
		w.lost = true
		return nil
	}
	w.set(n, e)
	return n
}

// all marks every file under n that git does not have yet.
func (w *walker) all(n *node) {
	files(n, func(f *node) {
		if !f.inGit {
			w.dirty[f] = true
		}
	})
}

func (w *walker) emptyTree() {
	w.lines = append(w.lines, DeleteAll())
	files(w.root, func(f *node) { f.inGit = false })
}

func (w *walker) remove(n *node) {
	p, inside := w.rel(n)
	switch {
	case inside > 0 && inGit(n):
		w.lines = append(w.lines, Delete(p))
	case inside < 0:
		w.emptyTree()
	}
	w.touched = w.touched || inside != 0
	detach(n)
	w.drop(n)
}

func (w *walker) move(n *node, to string) {
	was, inside := w.rel(n)
	had := inGit(n)
	oldParent, oldName := n.parent, n.name
	detach(n)
	if !w.attach(n, to) {
		n.parent, n.name = oldParent, oldName
		oldParent.kids[oldName] = n
		w.lost = true
		return
	}
	now, becomes := w.rel(n)
	w.touched = w.touched || inside != 0 || becomes != 0
	switch {
	case inside < 0 || becomes < 0:
		w.emptyTree()
		w.all(w.root)
		return
	case inside > 0 && had && becomes > 0 && w.opt.gitName(now) && w.opt.gitName(was):
		w.lines = append(w.lines, Rename(was, now))
	case inside > 0 && had:
		w.lines = append(w.lines, Delete(was))
		files(n, func(f *node) { f.inGit = false })
	}
	if becomes > 0 {
		w.all(n)
	}
}

func (w *walker) apply(c api.Change) {
	e := c.Entry
	n := w.ids[e.ID]
	if n == nil {
		// A folder that was only seen as part of a path has no id yet.
		at := e.Path
		if c.Kind == api.OpMove {
			at = c.From
		}
		if found := w.find(at); found != nil && found.id == "" {
			n, found.id = found, e.ID
			w.ids[e.ID] = found
		}
	}
	switch c.Kind {
	case api.OpDelete:
		if n == nil {
			w.lost = w.lost || len(w.folders) == 0
			return
		}
		w.remove(n)
		return
	case api.OpMove:
		if n != nil {
			w.move(n, e.Path)
			return
		}
		if len(w.folders) == 0 || e.Kind == api.Folder {
			w.lost = true
			return
		}
	case api.OpRestore:
		if e.Kind == api.Folder {
			// Some of what was known in it may be gone, which only a listing tells.
			if n != nil {
				w.lost = true
				return
			}
			w.folders = append(w.folders, e.ID)
		}
		if n != nil && path(n) != e.Path {
			w.move(n, e.Path)
		}
	}
	if n == nil {
		if n = w.add(e); n == nil {
			return
		}
	} else {
		if path(n) != e.Path || (n.kids == nil) != (e.Kind == api.File) {
			w.lost = true
			return
		}
		w.set(n, e)
	}
	_, inside := w.rel(n)
	w.touched = w.touched || inside > 0
	if n.kids == nil && inside > 0 {
		w.dirty[n] = true
	}
}

// load makes what is known of a folder be what the drive had after seq.
func (w *walker) load(ctx context.Context, folder string, seq int64) error {
	for opt := (api.ListOptions{Folder: folder, Recursive: true, AsOf: seq}); ; {
		page, err := w.d.List(ctx, opt)
		if err != nil {
			return err
		}
		if err := w.snapshot(page.Snapshot); err != nil {
			return err
		}
		for _, e := range page.Entries {
			if n := w.ids[e.ID]; n != nil && path(n) != e.Path {
				detach(n)
				w.drop(n)
			}
			if n := w.find(e.Path); n != nil && n.id != "" && n.id != e.ID {
				detach(n)
				w.drop(n)
			}
			if n := w.ids[e.ID]; n != nil {
				w.set(n, e)
			} else if n := w.find(e.Path); n != nil {
				w.set(n, e)
			} else {
				w.add(e)
			}
		}
		if opt.Cursor = page.Cursor; opt.Cursor == "" {
			return nil
		}
	}
}

func (w *walker) commit(ctx context.Context, changes []api.Change, from string) (bool, error) {
	w.seq = changes[0].Seq
	w.lines, w.dirty, w.folders, w.touched, w.lost = nil, map[*node]bool{}, nil, w.opt.Part == "", false
	for _, c := range changes {
		if w.apply(c); w.lost {
			break
		}
	}
	for _, id := range w.folders {
		n := w.ids[id]
		if n == nil || w.lost {
			continue
		}
		if err := w.load(ctx, path(n), w.seq); err != nil {
			return false, err
		}
		if _, inside := w.rel(n); inside != 0 {
			w.touched = true
			w.all(n)
		}
	}
	if w.lost {
		w.reset()
		w.lines, w.dirty, w.touched = []Change{DeleteAll()}, map[*node]bool{}, true
		if err := w.load(ctx, "", w.seq); err != nil {
			return false, err
		}
		w.all(w.root)
	}
	byPath := map[string]*node{}
	for n := range w.dirty {
		if p, inside := w.rel(n); !n.gone && inside > 0 {
			byPath[p] = n
		}
	}
	paths := slices.Sorted(maps.Keys(byPath))
	for i, p := range paths {
		n := byPath[p]
		if !w.opt.gitName(p) {
			w.stats.GitNames = append(w.stats.GitNames, p)
			continue
		}
		w.fetch(ctx, paths[i:], byPath)
		mark, err := w.blob(ctx, n)
		switch api.CodeOf(err) {
		case api.CodeNotFound, api.CodeForbidden:
			w.stats.Unreadable = append(w.stats.Unreadable, fmt.Sprintf("%s at commit %d", p, w.seq))
			if n.inGit {
				w.lines, n.inGit = append(w.lines, Delete(p)), false
			}
			continue
		}
		if err != nil {
			return false, fmt.Errorf("%s at commit %d: %w", p, w.seq, err)
		}
		line := Modify(p, mark, n.exec)
		line.blob = w.have[n.cid]
		w.lines, n.inGit = append(w.lines, line), true
	}
	if !w.touched {
		return false, nil
	}
	if err := w.write(changes, from); err != nil {
		return false, err
	}
	w.stats.Commits++
	if w.opt.Progress != nil {
		w.opt.Progress(w.stats.Commits, w.seq)
	}
	return true, nil
}

// blob sends the content of a file once, and returns its mark. Content that git
// already has gets no mark.
func (w *walker) blob(ctx context.Context, n *node) (int, error) {
	if w.have[n.cid] != "" {
		return 0, nil
	}
	if mark, ok := w.marks[n.cid]; ok {
		return mark, nil
	}
	if data := w.ahead[n.cid]; data != nil {
		w.mark++
		if err := w.out.Blob(w.mark, n.size, bytes.NewReader(data)); err != nil {
			return 0, err
		}
		w.marks[n.cid] = w.mark
		return w.mark, nil
	}
	r, err := api.OpenFile(ctx, w.d, n.id, n.rev)
	if err != nil {
		return 0, err
	}
	var first []byte
	if r.Entry.Size > 0 {
		// The first block is read before the blob is begun, so that one that may
		// not be read leaves the stream whole.
		first = make([]byte, min(r.Entry.Size, api.BlockSize))
		if _, err := r.ReadAt(first, 0); err != nil {
			return 0, err
		}
	}
	rest := io.NewSectionReader(r, int64(len(first)), r.Entry.Size-int64(len(first)))
	w.mark++
	if err := w.out.Blob(w.mark, r.Entry.Size, &joined{first, rest}); err != nil {
		return 0, err
	}
	w.marks[n.cid] = w.mark
	return w.mark, nil
}

// aheadBytes is small enough for a slow link to deliver in seconds.
const aheadBytes = 1 << 20

func (w *walker) small(cid string, size int64) bool {
	return size > 0 && size <= min(api.MaxInline, w.room) && api.ValidHash(cid) && w.marks[cid] == 0 && w.have[cid] == ""
}

// fetch gets the first path with the small files that git needs after it, in
// this commit and the later ones of the page. What it does not get is read alone.
func (w *walker) fetch(ctx context.Context, paths []string, byPath map[string]*node) {
	first := byPath[paths[0]]
	if _, asked := w.ahead[first.cid]; asked || !w.small(first.cid, first.size) {
		return
	}
	var ask []string
	ahead, total := map[string][]byte{}, int64(0)
	add := func(p, cid string, size int64) bool {
		if _, twice := ahead[cid]; twice || !w.small(cid, size) || !w.opt.gitName(p) {
			return true
		}
		if total += size; total > w.room {
			return false
		}
		data, here := w.ahead[cid]
		if !here {
			if len(ask) == api.MaxReadBlocks {
				return false
			}
			ask = append(ask, cid)
		}
		ahead[cid] = bytes.Clone(data) // else it keeps the whole reply in memory
		return true
	}
	more := true
	for i := 0; more && i < len(paths); i++ {
		n := byPath[paths[i]]
		more = add(paths[i], n.cid, n.size)
	}
	for i := 0; more && i < len(w.page) && w.page[i].Seq <= w.opt.UpTo; i++ {
		c, e := w.page[i], w.page[i].Entry
		p, inside := e.Path, true
		if w.opt.Part != "" {
			p, inside = strings.CutPrefix(p, w.opt.Part+"/")
		}
		if inside && c.Seq > w.seq && c.Kind != api.OpDelete && e.Kind == api.File {
			more = add(p, e.CID, e.Size)
		}
	}
	got, err := api.ReadBlocks(ctx, w.d, ask)
	if err != nil {
		// An old server has no such request, and a bad link may only let short
		// replies through.
		if w.room /= 4; w.room < api.MaxInline {
			w.room = 0
		}
	}
	for i, cid := range ask {
		if i >= len(got) {
			delete(ahead, cid)
		} else if api.HashBlock(got[i]) == cid {
			ahead[cid] = got[i]
		}
	}
	w.ahead = ahead
}

// joined reads bytes and then a reader, filling the buffer from one of them at a
// time so that whole blocks stay whole.
type joined struct {
	first []byte
	rest  io.Reader
}

func (j *joined) Read(p []byte) (int, error) {
	if len(j.first) > 0 {
		n := copy(p, j.first)
		j.first = j.first[n:]
		return n, nil
	}
	return j.rest.Read(p)
}

func (w *walker) write(changes []api.Change, from string) error {
	c := changes[0]
	for _, o := range changes {
		if o.Entry.Rev == o.Seq {
			c = o
			break
		}
	}
	a := c.Entry.Actor
	committer := Ident{Name: a.Name, Email: a.User + "@bonito", Time: c.Time.UTC()}
	author := committer
	if a.Label != "" && (a.Kind == api.AgentToken || a.Kind == api.SandboxToken) {
		author.Name = a.Name + " (" + a.Label + ")"
	}
	if p := c.Past; p != nil {
		author = Ident{Name: p.Author, Email: p.Email, Time: p.Time}
		if p.Time.Unix() < 0 {
			w.stats.Early++
		}
	}
	message := Trailers{Seq: c.Seq, Drive: w.opt.Info.ID, User: a.User, Session: names.Line(a.Session)}.Add(c.Message)
	return w.out.Commit(w.opt.Ref, from, author, committer, message, w.lines)
}

func (w *walker) countEmpty(n *node) (holds bool) {
	if n.kids == nil {
		return true
	}
	for _, k := range n.kids {
		holds = w.countEmpty(k) || holds
	}
	if _, inside := w.rel(n); !holds && inside > 0 {
		w.stats.EmptyFolders++
	}
	return holds
}
