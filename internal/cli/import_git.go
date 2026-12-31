package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/gitio"
	"github.com/bonito-labs/drive/internal/names"
	"github.com/bonito-labs/drive/internal/store"
)

const (
	maxImportMessage = 10000
	// importInline is how much content goes inside one commit; the rest goes ahead as blocks.
	importInline = 8 << 20
	importTemp   = ".bonito-move-"
)

// gitNode is a file or folder of the drive folder that history is brought into.
type gitNode struct {
	name   string
	parent *gitNode
	kids   map[string]*gitNode // by folded name; nil for a file
	rev    int64
	git    string // the path it has in git, if that is known
	cid    string // the content it had on the drive, until this import writes it
}

func (n *gitNode) path() string {
	if n.parent == nil {
		return ""
	}
	return join(n.parent.path(), n.name)
}

func (n *gitNode) detach() { delete(n.parent.kids, names.Fold(n.name)) }

func (n *gitNode) files() int {
	if n.kids == nil {
		return 1
	}
	total := 0
	for _, k := range n.kids {
		total += k.files()
	}
	return total
}

// empty reports whether there is no file in a folder.
func (n *gitNode) empty() bool {
	if n.kids == nil {
		return false
	}
	for _, k := range n.kids {
		if !k.empty() {
			return false
		}
	}
	return true
}

type gitOp struct {
	kind     api.OpKind
	node     *gitNode
	from, to string // below the target
	blob     string
	exec     bool
}

type gitImport struct {
	d      api.Drive
	target string
	root   *gitNode
	seq    int64

	ops     []gitOp
	emptied map[*gitNode]bool // folders that lost something in this commit
	moves   int

	leftOut map[string]map[string]bool // why, and which paths
	own     map[string]bool            // folders of the repository that are a home of Bonito, or its data
}

type gitImportSummary struct {
	printed   string         // the drive as DRIVE:PATH takes it
	Drive     string         `json:"drive"`
	To        string         `json:"to"`
	DryRun    bool           `json:"dry_run,omitempty"`
	Commits   int            `json:"commits"`
	Merges    int            `json:"merges,omitempty"`
	Already   int            `json:"already_there,omitempty"`
	Nothing   int            `json:"with_nothing_to_keep,omitempty"`
	Split     int            `json:"split,omitempty"`
	Shortened int            `json:"messages_shortened,omitempty"`
	LeftOut   map[string]int `json:"left_out,omitempty"`
	Shallow   bool           `json:"shallow,omitempty"`
	Seconds   float64        `json:"seconds"`
}

func (g *gitImport) leave(why, p string) {
	if g.leftOut[why] == nil {
		g.leftOut[why] = map[string]bool{}
	}
	g.leftOut[why][p] = true
}

// walk follows a path by folded names. exact is false if a name on the way is
// spelled in another way.
func (g *gitImport) walk(p string) (n *gitNode, exact bool) {
	n, exact = g.root, true
	for part := range strings.SplitSeq(p, "/") {
		if n = n.kids[names.Fold(part)]; n == nil {
			return nil, exact
		}
		exact = exact && n.name == part
	}
	return n, exact
}

// file is the file that git has at a path, or nil.
func (g *gitImport) file(gitPath string) *gitNode {
	p, err := names.Clean(gitPath)
	if err != nil {
		return nil
	}
	if n, exact := g.walk(p); n != nil && exact && n.kids == nil && (n.git == "" || n.git == gitPath) {
		return n
	}
	return nil
}

func (g *gitImport) attach(n *gitNode, p string) {
	parts := strings.Split(p, "/")
	at := g.root
	for _, part := range parts[:len(parts)-1] {
		next := at.kids[names.Fold(part)]
		if next == nil {
			next = &gitNode{name: part, parent: at, kids: map[string]*gitNode{}}
			at.kids[names.Fold(part)] = next
		}
		at = next
	}
	n.name, n.parent = parts[len(parts)-1], at
	at.kids[names.Fold(n.name)] = n
}

func (g *gitImport) emit(op gitOp) {
	if op.kind == api.OpPut {
		op.node.cid = ""
	}
	g.ops = append(g.ops, op)
}

func (g *gitImport) delete(n *gitNode) {
	g.emit(gitOp{kind: api.OpDelete, node: n, from: n.path()})
	g.emptied[n.parent] = true
	n.detach()
}

func (g *gitImport) move(n *gitNode, to string) {
	g.emit(gitOp{kind: api.OpMove, node: n, from: n.path(), to: to})
	g.emptied[n.parent] = true
	n.detach()
	g.attach(n, to)
}

// free reports whether n can be put at p. A folder in the way that has no files
// left is deleted.
func (g *gitImport) free(n *gitNode, p string) bool {
	at := g.root
	parts := strings.Split(p, "/")
	for i, part := range parts {
		next := at.kids[names.Fold(part)]
		last := i == len(parts)-1
		switch {
		case next == nil:
			return true
		case next == n:
			return last
		case next.empty() && (last || next.name != part):
			g.delete(next)
			return true
		case last || next.kids == nil || next.name != part:
			return false
		}
		at = next
	}
	return false
}

// keeps reports whether a file of git can be on the drive, and where.
func (g *gitImport) keeps(f gitio.File) (string, bool) {
	switch {
	case f.Mode == "120000":
		g.leave("links", f.Path)
	case f.Mode == "160000":
		g.leave("submodules", f.Path)
	case g.isOwn(f.Path):
		g.leave(ownFolder, f.Path)
	case names.Local(f.Path):
		g.leave("files that stay on a computer", f.Path)
	default:
		p, err := names.Clean(f.Path)
		if err == nil {
			return p, true
		}
		g.leave("names a drive cannot hold", f.Path)
	}
	return "", false
}

func (g *gitImport) isOwn(p string) bool {
	for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
		if g.own[dir] {
			return true
		}
	}
	return false
}

// findOwn looks through all of the history for sign-ins, storage keys and the
// data of a server that someone committed.
func (g *gitImport) findOwn(ctx context.Context, repo, last string, blobs *catFile) error {
	g.own = map[string]bool{}
	found, err := gitOutput(ctx, repo, append(slices.Clone(gitio.LogArgs), last, "--", ":(glob)**/config.json", ":(glob)**/bonito.db", ":(glob)**/bucket.json", ":(glob)**/cloud/*.json")...)
	if err != nil {
		return err
	}
	return gitio.ReadLog(strings.NewReader(found), func(c gitio.LogCommit) error {
		for _, f := range c.Files {
			if f.Status == 'D' || !strings.HasPrefix(f.Mode, "100") {
				continue
			}
			r, _, err := blobs.open(f.Blob)
			if err != nil {
				return err
			}
			content, err := io.ReadAll(io.LimitReader(r, 1<<20))
			if err := errors.Join(err, blobs.end(r)); err != nil {
				return err
			}
			dir, ours := path.Dir(f.Path), false
			switch path.Base(f.Path) {
			case "config.json":
				ours = signsIn(content)
			case bucketKeys:
				ours = store.IsKeys(bucketKeys, content)
			case "bonito.db":
				ours = bytes.HasPrefix(content, []byte(databaseMagic))
			}
			if path.Base(dir) == "cloud" && cloud.IsKey(path.Base(f.Path), content) {
				dir, ours = path.Dir(dir), true
			}
			if ours && dir == "." {
				return fmt.Errorf("This repository holds Bonito's own folder, with sign-ins or keys, so its history stays on your computer. %s in commit %.10s is one of them.", oneLine(f.Path), c.ID)
			}
			g.own[dir] = g.own[dir] || ours
		}
		return nil
	})
}

type gitRename struct {
	node *gitNode
	to   string
	file gitio.File
}

// plan turns what a git commit changed into operations, in an order in which
// each of them is possible.
func (g *gitImport) plan(files []gitio.File) {
	g.ops, g.emptied = nil, map[*gitNode]bool{}
	gone := map[*gitNode]bool{}
	var renames []gitRename
	var puts []gitio.File
	for _, f := range files {
		switch f.Status {
		case 'D':
			if n := g.file(f.Path); n != nil {
				gone[n] = true
			}
		case 'R':
			from := g.file(f.From)
			to, ok := g.keeps(f)
			switch {
			case !ok && from != nil:
				gone[from] = true
			case ok && from != nil:
				renames = append(renames, gitRename{from, to, f})
			case ok:
				puts = append(puts, f)
			}
		default:
			if _, ok := g.keeps(f); ok {
				puts = append(puts, f)
			} else if n := g.file(f.Path); n != nil {
				gone[n] = true
			}
		}
	}
	g.deleteGone(gone, renames, puts)
	renames = g.moveFolders(renames)
	g.moveFiles(renames)
	for _, f := range puts {
		g.put(f)
	}
	g.prune()
}

func (g *gitImport) put(f gitio.File) {
	p, err := names.Clean(f.Path)
	if err != nil {
		return
	}
	n := g.file(f.Path)
	if n == nil {
		n = &gitNode{git: f.Path}
		if !g.free(n, p) {
			g.leave("names that differ only in case", f.Path)
			return
		}
		g.attach(n, p)
	}
	g.emit(gitOp{kind: api.OpPut, node: n, to: p, blob: f.Blob, exec: f.Mode == "100755"})
}

// deleteGone deletes a whole folder at once where all of it goes and nothing
// comes into it.
func (g *gitImport) deleteGone(gone map[*gitNode]bool, renames []gitRename, puts []gitio.File) {
	if len(gone) == 0 {
		return
	}
	used := map[string]bool{} // folded folders that something comes into
	use := func(p string) {
		for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
			used[names.Fold(dir)] = true
		}
	}
	for _, r := range renames {
		use(r.to)
	}
	for _, f := range puts {
		use(f.Path)
	}
	all := map[*gitNode]bool{}
	var whole func(n *gitNode) bool
	whole = func(n *gitNode) bool {
		if n.kids == nil {
			return gone[n]
		}
		if v, ok := all[n]; ok {
			return v
		}
		v := true
		for _, k := range n.kids {
			v = whole(k) && v
		}
		all[n] = v
		return v
	}
	var tops []*gitNode
	seen := map[*gitNode]bool{}
	for n := range gone {
		for n.parent != g.root && whole(n.parent) && !used[names.Fold(n.parent.path())] {
			n = n.parent
		}
		if !seen[n] {
			seen[n] = true
			tops = append(tops, n)
		}
	}
	slices.SortFunc(tops, func(a, b *gitNode) int { return cmp.Compare(a.path(), b.path()) })
	for _, n := range tops {
		g.delete(n)
	}
}

// moveFolders makes one move of a folder whose files were all renamed alike, and
// returns the renames that are left. A file that also changed is put after.
func (g *gitImport) moveFolders(renames []gitRename) []gitRename {
	type pair struct{ from, to string }
	alike := map[pair][]int{}
	for i, r := range renames {
		from, to := strings.Split(r.node.path(), "/"), strings.Split(r.to, "/")
		for k := 1; k < len(from) && k < len(to) && from[len(from)-k] == to[len(to)-k]; k++ {
			p := pair{strings.Join(from[:len(from)-k], "/"), strings.Join(to[:len(to)-k], "/")}
			alike[p] = append(alike[p], i)
		}
		// A folder that changed only the case of its name.
		for k := range min(len(from), len(to)) - 1 {
			if from[k] != to[k] && names.Fold(from[k]) == names.Fold(to[k]) {
				p := pair{strings.Join(from[:k+1], "/"), strings.Join(to[:k+1], "/")}
				if !slices.Contains(alike[p], i) {
					alike[p] = append(alike[p], i)
				}
			}
		}
	}
	pairs := slices.SortedFunc(maps.Keys(alike), func(a, b pair) int {
		return cmp.Or(cmp.Compare(len(a.from), len(b.from)), cmp.Compare(a.from, b.from), cmp.Compare(a.to, b.to))
	})
	done := map[int]bool{}
	for _, p := range pairs {
		dir, exact := g.walk(p.from)
		if dir == nil || !exact || dir.kids == nil || len(alike[p]) != dir.files() ||
			names.Within(names.Fold(p.to), names.Fold(p.from)) && names.Fold(p.to) != names.Fold(p.from) {
			continue
		}
		fits := !slices.ContainsFunc(alike[p], func(i int) bool {
			return done[i] || renames[i].to != p.to+strings.TrimPrefix(renames[i].node.path(), p.from)
		})
		if there, _ := g.walk(p.to); !fits || there != nil && there != dir || !g.free(dir, p.to) {
			continue
		}
		g.move(dir, p.to)
		for _, i := range alike[p] {
			done[i] = true
		}
	}
	var left []gitRename
	for i, r := range renames {
		if !done[i] {
			left = append(left, r)
			continue
		}
		r.node.git = r.file.Path
		g.emit(gitOp{kind: api.OpPut, node: r.node, to: r.to, blob: r.file.Blob, exec: r.file.Mode == "100755"})
	}
	return left
}

func (g *gitImport) moveFiles(renames []gitRename) {
	aside := map[*gitNode]bool{}
	for len(renames) > 0 {
		waiting := renames[:0:0]
		for _, r := range renames {
			if !g.free(r.node, r.to) {
				waiting = append(waiting, r)
				continue
			}
			g.move(r.node, r.to)
			r.node.git = r.file.Path
			g.emit(gitOp{kind: api.OpPut, node: r.node, to: r.to, blob: r.file.Blob, exec: r.file.Mode == "100755"})
		}
		if len(waiting) == len(renames) {
			// Each is in another's way: set one aside, or give it up.
			i := slices.IndexFunc(waiting, func(r gitRename) bool { return !aside[r.node] })
			if i < 0 {
				g.leave("names that differ only in case", waiting[0].file.Path)
				g.delete(waiting[0].node)
				waiting = waiting[1:]
			} else {
				g.moves++
				aside[waiting[i].node] = true
				g.move(waiting[i].node, importTemp+strconv.Itoa(g.moves))
			}
		}
		renames = waiting
	}
}

// prune deletes the folders that this commit left without a file, as git has no
// empty folders.
func (g *gitImport) prune() {
	var tops []*gitNode
	seen := map[*gitNode]bool{}
	for n := range g.emptied {
		if n == g.root || !n.empty() {
			continue
		}
		attached := func(n *gitNode) bool {
			for ; n.parent != nil; n = n.parent {
				if n.parent.kids[names.Fold(n.name)] != n {
					return false
				}
			}
			return n == g.root
		}
		if !attached(n) {
			continue
		}
		for n.parent != g.root && n.parent.empty() {
			n = n.parent
		}
		if !seen[n] {
			seen[n] = true
			tops = append(tops, n)
		}
	}
	slices.SortFunc(tops, func(a, b *gitNode) int { return cmp.Compare(a.path(), b.path()) })
	for _, n := range tops {
		g.delete(n)
	}
}

// catFile reads blobs of a repository, one after another.
type catFile struct {
	ask  io.Writer
	said *bufio.Reader
}

func (c *catFile) open(blob string) (io.Reader, int64, error) {
	if _, err := fmt.Fprintln(c.ask, blob); err != nil {
		return nil, 0, err
	}
	line, err := c.said.ReadString('\n')
	if err != nil {
		return nil, 0, fmt.Errorf("git cat-file: %w", err)
	}
	f := strings.Fields(line)
	if len(f) != 3 || f[1] != "blob" {
		return nil, 0, fmt.Errorf("The repository does not have the content %s. Is it a partial clone?", blob)
	}
	size, err := strconv.ParseInt(f[2], 10, 64)
	if err != nil {
		return nil, 0, err
	}
	return io.LimitReader(c.said, size), size, nil
}

// end reads past what is left of a blob.
func (c *catFile) end(r io.Reader) error {
	if _, err := io.Copy(io.Discard, r); err != nil {
		return err
	}
	_, err := c.said.Discard(1)
	return err
}

func retrying(ctx context.Context, do func() error) error {
	since := time.Now()
	for pause := 100 * time.Millisecond; ; pause = min(2*pause, 2*time.Second) {
		err := do()
		switch api.CodeOf(err) {
		case api.CodeUnavailable, api.CodeRateLimited:
			if time.Since(since) < time.Minute {
				select {
				case <-time.After(pause):
					continue
				case <-ctx.Done():
					return ctx.Err()
				}
			}
		}
		return err
	}
}

// content sends a blob ahead as far as needed and returns what the put needs.
func (g *gitImport) content(ctx context.Context, blobs *catFile, blob string, limit int64, inline *int) (content *api.Content, tooLarge bool, err error) {
	err = retrying(ctx, func() error {
		r, size, err := blobs.open(blob)
		if err != nil {
			return err
		}
		content, tooLarge = nil, limit > 0 && size > limit
		if !tooLarge {
			content, err = api.Upload(ctx, g.d, r)
		}
		if end := blobs.end(r); end != nil {
			return end
		}
		return err
	})
	if err != nil || tooLarge {
		return nil, tooLarge, err
	}
	if len(content.Blocks) == 0 && len(content.Inline) > 0 {
		if *inline += len(content.Inline); *inline > importInline {
			hash := api.HashBlock(content.Inline)
			err = retrying(ctx, func() error { return g.d.PutBlock(ctx, hash, content.Inline) })
			content = &api.Content{Size: content.Size, Blocks: []string{hash}}
		}
	}
	return content, false, err
}

// unchanged refuses a commit that would replace or delete a file someone changed
// on the drive after an earlier import. What a stopped import already did of
// this commit is fine.
func (g *gitImport) unchanged(c gitio.LogCommit, limit int64, blobs *catFile) error {
	const tooLarge = "too large"
	ids := map[string]string{}
	var buf []byte
	id := func(mode, blob string) (string, error) {
		if !strings.HasPrefix(mode, "100") {
			return "", nil
		}
		if id, ok := ids[blob]; ok {
			return id, nil
		}
		r, size, err := blobs.open(blob)
		if err != nil {
			return "", err
		}
		id := tooLarge
		if limit <= 0 || size <= limit {
			if buf == nil {
				buf = make([]byte, api.BlockSize)
			}
			if id, err = blobContentID(r, size, buf); err != nil {
				return "", err
			}
		}
		ids[blob] = id
		return id, blobs.end(r)
	}
	for _, f := range c.Files {
		before := cmp.Or(f.From, f.Path)
		for _, p := range slices.Compact([]string{before, f.Path}) {
			n := g.file(p)
			if n == nil || n.cid == "" {
				continue
			}
			old, err := id(f.OldMode, f.OldBlob)
			if err != nil {
				return err
			}
			// The drive kept an earlier version, as it could not take this one.
			ours := old == n.cid || p == before && old == tooLarge
			for i := -1; i < len(c.Files) && !ours; i++ {
				other := f
				if i >= 0 {
					other = c.Files[i]
				}
				for _, side := range [][2]string{{other.Mode, other.Blob}, {other.OldMode, other.OldBlob}} {
					have, err := id(side[0], side[1])
					if err != nil {
						return err
					}
					ours = ours || have == n.cid
				}
			}
			if !ours {
				return api.Errorf(api.CodeExists, "%s has changes on the drive that did not come from this repository, and commit %.10s changes it too. Give the file another name on the drive to keep both.", oneLine(join(g.target, n.path())), c.ID)
			}
		}
	}
	return nil
}

// send makes the planned operations of one git commit into one drive commit, or
// into several if there are too many.
func (g *gitImport) send(ctx context.Context, c gitio.LogCommit, message, session string, limit int64, blobs *catFile) (parts int, err error) {
	ops := g.ops
	for len(ops) > 0 {
		n := min(len(ops), api.MaxOps)
		chunk := ops[:n]
		ops = ops[n:]
		past := &api.Past{Author: clip(c.Author.Name, 200), Email: clip(c.Author.Email, 200), Time: c.Author.Time, ID: c.ID}
		if len(ops) > 0 {
			past.ID += "+" // more of this git commit follows
		}
		req := api.CommitRequest{Key: api.NewKey(), Message: message, Session: session}
		req.Past = past
		inline := 0
		var sent []gitOp
		for _, p := range chunk {
			op := api.Op{Kind: p.kind, Base: p.node.rev}
			switch p.kind {
			case api.OpDelete:
				op.Path = join(g.target, p.from)
				if p.node.kids != nil {
					op.Base = g.seq
				}
			case api.OpMove:
				op.Path, op.To = join(g.target, p.from), join(g.target, p.to)
			case api.OpPut:
				content, tooLarge, err := g.content(ctx, blobs, p.blob, limit, &inline)
				if err != nil {
					return parts, err
				}
				if tooLarge {
					g.leave("files that are too large", p.node.git)
					if p.node.rev == 0 && p.node.parent.kids[names.Fold(p.node.name)] == p.node {
						p.node.detach()
					}
					continue
				}
				at := c.Author.Time
				op.Path, op.Content, op.Exec, op.ModTime = join(g.target, p.to), content, p.exec, &at
			}
			req.Ops = append(req.Ops, op)
			sent = append(sent, p)
		}
		if len(req.Ops) == 0 {
			continue
		}
		var result api.CommitResult
		for try := 0; ; try++ {
			err := retrying(ctx, func() (err error) {
				result, err = g.d.Commit(ctx, req)
				return err
			})
			if api.CodeOf(err) != api.CodeMissing || try == 3 {
				if err != nil {
					return parts, err
				}
				break
			}
			// The server cleaned up what was sent long ago, so send it again.
			inline = 0
			for i, p := range sent {
				if p.kind == api.OpPut {
					if req.Ops[i].Content, _, err = g.content(ctx, blobs, p.blob, limit, &inline); err != nil {
						return parts, err
					}
				}
			}
		}
		if result.Seq > g.seq {
			parts++
			g.seq = result.Seq
		}
		for i, p := range sent {
			if p.kind != api.OpDelete && i < len(result.Results) {
				p.node.rev = result.Results[i].Entry.Rev
			}
			// Folders made on the way are of this commit.
			for dir := p.node.parent; dir != nil && dir != g.root && dir.rev == 0; dir = dir.parent {
				dir.rev = result.Seq
			}
		}
	}
	return parts, nil
}

// load reads what is in the target folder now.
func (g *gitImport) load(ctx context.Context) (files int, err error) {
	err = eachEntry(ctx, g.d, api.ListOptions{Folder: g.target, Recursive: true}, func(entries []api.Entry) error {
		for _, e := range entries {
			n := &gitNode{rev: e.Rev, cid: e.CID}
			if e.Kind == api.Folder {
				n.kids = map[string]*gitNode{}
			} else {
				files++
			}
			rel := strings.TrimPrefix(strings.TrimPrefix(e.Path, g.target), "/")
			if old, _ := g.walk(rel); old != nil {
				old.rev = e.Rev
				continue
			}
			g.attach(n, rel)
		}
		return nil
	})
	if api.CodeOf(err) == api.CodeNotFound {
		err = nil
	}
	return files, err
}

// imported finds how far an earlier import of this history got.
func imported(ctx context.Context, d api.Drive, target string, at map[string]int) (next int, found bool, err error) {
	for opt := (api.HistoryOptions{Path: target}); ; {
		page, err := d.History(ctx, opt)
		if err != nil {
			return 0, false, err
		}
		for _, c := range page.Changes {
			past := c.Past
			if past == nil {
				continue
			}
			id, partly := strings.CutSuffix(past.ID, "+")
			if i, ok := at[id]; ok {
				if !partly {
					i++
				}
				return i, true, nil
			}
		}
		if !page.More {
			return 0, false, nil
		}
		opt.Before = page.Next
	}
}

func importMessage(message string) (string, gitio.Trailers, bool) {
	body, trailers := gitio.Strip(message)
	body = names.Text(strings.TrimRight(body, "\n"))
	if len(body) <= maxImportMessage {
		return body, trailers, false
	}
	return clip(body, maxImportMessage), trailers, true
}

// clip cuts text to a number of bytes, between two characters.
func clip(s string, most int) string {
	if len(s) <= most {
		return s
	}
	for most > 0 && !utf8.RuneStart(s[most]) {
		most--
	}
	return s[:most]
}

func (c *fileCall) importGit(ctx context.Context, repo, arg string, dry bool) error {
	start := time.Now()
	repo, err := filepath.Abs(repo)
	if err != nil {
		return err
	}
	up, err := gitOutput(ctx, repo, "rev-parse", "--show-cdup")
	if err != nil {
		return err
	}
	if strings.TrimSpace(up) != "" {
		return Usagef("%s is inside a repository. Give its top folder.", oneLine(repo))
	}
	if _, err := gitOutput(ctx, repo, "rev-parse", "-q", "--verify", "HEAD"); err != nil {
		return fmt.Errorf("%s has no commits on the branch it is on.", repo)
	}
	chain, err := gitOutput(ctx, repo, "rev-list", "--first-parent", "--reverse", "HEAD", "--")
	if err != nil {
		return err
	}
	ids := strings.Fields(chain)
	at := make(map[string]int, len(ids))
	for i, id := range ids {
		at[id] = i
	}
	merges, err := gitOutput(ctx, repo, "rev-list", "--first-parent", "--merges", "--count", "HEAD", "--")
	if err != nil {
		return err
	}
	shallow, err := gitOutput(ctx, repo, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}

	d, target, err := c.openTarget(ctx, arg)
	if err != nil {
		return err
	}
	info, err := d.Info(ctx)
	if err != nil {
		return err
	}
	if !dry && !info.Write {
		return api.Errorf(api.CodeForbidden, "This access is read only.")
	}
	if err := checkTarget(ctx, d, info, target); err != nil {
		return err
	}
	g := &gitImport{d: d, target: target, root: &gitNode{kids: map[string]*gitNode{}}, seq: info.Seq, leftOut: map[string]map[string]bool{}}
	there, err := g.load(ctx)
	if err != nil {
		return err
	}
	next, resumed, err := imported(ctx, d, target, at)
	if err != nil {
		return err
	}
	if !resumed && there > 0 {
		return api.Errorf(api.CodeExists, "%s has files, and they did not come from this repository. Give an empty folder.", orTop(target))
	}

	s := &gitImportSummary{printed: c.spelled(ctx, info), Drive: info.Name, To: orTop(target), DryRun: dry, Already: next, Shallow: strings.TrimSpace(shallow) == "true"}
	s.Merges, _ = strconv.Atoi(strings.TrimSpace(merges))

	status := newLive(c.env.Stderr)
	defer status.stop()
	var done atomic.Int64
	status.show(func() string {
		return fmt.Sprintf("%s of %s commits", count(int(done.Load())), count(len(ids)-next))
	})

	if next < len(ids) {
		err = g.replay(ctx, c, repo, ids, next, info.Limits.MaxFileSize, dry, s, &done)
	}
	status.stop()
	s.LeftOut = map[string]int{}
	for why, paths := range g.leftOut {
		s.LeftOut[why] = len(paths)
	}
	s.Seconds = time.Since(start).Seconds()
	if err != nil {
		stopped := fmt.Sprintf("%s of %s commits were imported. Run the same command again to go on.", count(next+s.Commits), count(len(ids)))
		if ctx.Err() != nil {
			return Exit(ExitFailed, errors.New("Stopped. "+stopped))
		}
		return Exit(exitStatus(err), fmt.Errorf("%s %s", message(err), stopped))
	}
	if c.json {
		return c.printJSON(s)
	}
	return writeGitImport(c.env.Stdout, s)
}

func (g *gitImport) replay(ctx context.Context, c *fileCall, repo string, ids []string, next int, limit int64, dry bool, s *gitImportSummary, done *atomic.Int64) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cat := gitCommand(ctx, repo, "cat-file", "--batch")
	in, err := cat.StdinPipe()
	if err != nil {
		return err
	}
	contents, err := cat.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cat.Start(); err != nil {
		return gitError(err, "")
	}
	defer func() {
		in.Close()
		cancel()
		_ = cat.Wait()
	}()
	blobs := &catFile{ask: in, said: bufio.NewReaderSize(contents, 1<<16)}
	if err := g.findOwn(ctx, repo, ids[len(ids)-1], blobs); err != nil {
		return err
	}
	span := ids[len(ids)-1]
	if next > 0 {
		span = ids[next-1] + ".." + span
	}
	var said bytes.Buffer
	log := gitCommand(ctx, repo, append(slices.Clone(gitio.LogArgs), span, "--")...)
	log.Stderr = &said
	out, err := log.StdoutPipe()
	if err != nil {
		return err
	}
	if err := log.Start(); err != nil {
		return gitError(err, "")
	}
	err = gitio.ReadLog(out, func(commit gitio.LogCommit) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := g.unchanged(commit, limit, blobs); err != nil {
			return err
		}
		g.plan(commit.Files)
		message, trailers, shortened := importMessage(commit.Message)
		by := cmp.Or(trailers.Session, session(c.env))
		if len(by) > 200 {
			by = ""
		}
		parts := (len(g.ops) + api.MaxOps - 1) / api.MaxOps
		if !dry {
			var err error
			if parts, err = g.send(ctx, commit, message, by, limit, blobs); err != nil {
				return err
			}
		}
		s.Commits++
		done.Add(1)
		switch {
		case parts == 0:
			s.Nothing++
		case parts > 1:
			s.Split++
		}
		if shortened {
			s.Shortened++
		}
		return nil
	})
	if err != nil {
		cancel()
		_ = log.Wait()
		return err
	}
	if err := log.Wait(); err != nil {
		return gitError(err, said.String())
	}
	return nil
}

func writeGitImport(w io.Writer, s *gitImportSummary) error {
	out := &strings.Builder{}
	verb, tail := "Imported", ""
	if s.DryRun {
		verb, tail = "Would import", " Nothing was sent."
	}
	fmt.Fprintf(out, "%s %s to %s.%s\n", verb, commitCount(s.Commits), oneLine(cmp.Or(s.printed, s.Drive)+":"+s.To), tail)
	if s.Already > 0 {
		fmt.Fprintf(out, "Already there: %s.\n", commitCount(s.Already))
	}
	if s.Merges > 0 {
		fmt.Fprintf(out, "Merges: %s. Each is one commit, with what it changed on this branch.\n", count(s.Merges))
	}
	if s.Nothing > 0 {
		fmt.Fprintf(out, "With nothing a drive keeps: %s.\n", commitCount(s.Nothing))
	}
	if s.Split > 0 {
		fmt.Fprintf(out, "Too big for one commit and split: %s.\n", commitCount(s.Split))
	}
	if s.Shortened > 0 {
		fmt.Fprintf(out, "Long messages cut short: %s.\n", count(s.Shortened))
	}
	if s.Shallow {
		fmt.Fprintln(out, "This clone does not have all of the history.")
	}
	if len(s.LeftOut) > 0 {
		var kinds []string
		for _, name := range slices.Sorted(maps.Keys(s.LeftOut)) {
			kinds = append(kinds, fmt.Sprintf("%s (%s)", name, count(s.LeftOut[name])))
		}
		fmt.Fprintf(out, "Left out: %s\n", strings.Join(kinds, ", "))
	}
	_, err := io.WriteString(w, out.String())
	return err
}
