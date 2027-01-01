package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

const (
	maxFileSize = 1 << 40
	// maxScan bounds how much one page looks at, so that a filter that matches
	// little still answers soon. The page then has a cursor and few entries.
	maxScan = 20000
)

// Drive is one drive as one token may use it. Every call checks the token again.
type Drive struct {
	s  *Store
	by *Account
	n  int64
	id string
	of string // for a draft, the id of its drive
}

var _ api.Drive = (*Drive)(nil)

// access is what a token may do in a drive, as of the transaction it was read in.
type access struct {
	*scope
	tree   *tree
	name   string
	seq    int64
	role   api.Role
	write  bool
	actor  api.Actor
	holder string // who a block upload belongs to
	of     string // for a draft, the id of its drive
	forked int64  // and the seq it began at
}

func (d *Drive) view(ctx context.Context, fn func(a access) error) error {
	return d.s.read(ctx, func(q *conn) error {
		a, err := d.access(q)
		if err != nil {
			return err
		}
		a.scope.ctx = ctx
		return fn(a)
	})
}

func (d *Drive) Info(ctx context.Context) (api.DriveInfo, error) {
	var info api.DriveInfo
	err := d.view(ctx, func(a access) error {
		info = a.info(d.s, d.id)
		return nil
	})
	return info, err
}

func (a access) info(s *Store, id string) api.DriveInfo {
	return api.DriveInfo{ID: id, Name: a.name, Seq: a.seq, Epoch: s.epoch, Prefix: a.path, Write: a.write, Role: a.role, Limits: api.Limits{MaxFileSize: maxFileSize}, Draft: a.of, Forked: a.forked}
}

func (a access) snapshot(s *Store) *api.Snapshot {
	return &api.Snapshot{Epoch: s.epoch, Seq: a.seq}
}

func (d *Drive) Stat(ctx context.Context, p string) (api.Entry, error) {
	d.s.touch()
	p, err := names.Clean(p)
	if err != nil {
		return api.Entry{}, err
	}
	var e api.Entry
	err = d.view(ctx, func(a access) error {
		n, ok, err := a.tree.find(p)
		if err != nil {
			return err
		}
		if !ok || !a.sees(p) {
			return notFound()
		}
		e = n.Entry
		return a.veil(&e)
	})
	return e, err
}

func (d *Drive) StatID(ctx context.Context, id string) (api.Entry, error) {
	d.s.touch()
	var e api.Entry
	err := d.view(ctx, func(a access) error {
		p, alive, err := a.tree.path(id)
		if err != nil {
			return err
		}
		if !alive || p == "" || !a.sees(p) {
			return notFound()
		}
		n, _, err := a.tree.node(id)
		n.Path = p
		e = n.Entry
		if err != nil {
			return err
		}
		return a.veil(&e)
	})
	return e, err
}

func (d *Drive) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	result, err := d.apply(ctx, req)
	d.veilAnswer(ctx, &result, err)
	return result, err
}

func pageLimit(limit int) int {
	if limit <= 0 || limit > api.MaxPage {
		return api.MaxPage
	}
	return limit
}

func (d *Drive) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	d.s.touch()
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
	page := api.EntryPage{Entries: []api.Entry{}}
	limit, scanned, last := pageLimit(opt.Limit), 0, opt.Cursor
	// add puts an entry on the page and reports whether there is room to go on.
	// An entry that the caller may not know of has no key, since a cursor shows its key.
	add := func(n node, key string, fits bool) (bool, error) {
		if fits && len(page.Entries) == limit || scanned >= maxScan && last != opt.Cursor {
			page.Cursor = last
			return false, ctx.Err()
		}
		scanned++
		if key != "" {
			last = key
		}
		if fits {
			page.Entries = append(page.Entries, n.Entry)
		}
		return true, ctx.Err()
	}
	err = d.view(ctx, func(a access) (err error) {
		page.Snapshot = a.snapshot(d.s)
		defer func() {
			for i := 0; err == nil && i < len(page.Entries); i++ {
				err = a.veil(&page.Entries[i])
			}
		}()
		if opt.Deleted && opt.Gone != "" {
			page.Gone, err = a.gone(d.n, opt.Gone, limit)
			return err
		}
		if opt.Deleted {
			return a.trash(opt, glob, add)
		}
		t, scope := a.tree, a.path
		if opt.AsOf > 0 && opt.AsOf < a.seq {
			var there bool
			var err error
			if scope, there, err = a.at(opt.AsOf); err != nil {
				return err
			}
			if !there && opt.Folder != a.path && names.Within(a.path, opt.Folder) {
				return nil
			} else if !there {
				return notFound()
			}
			t = t.q.tree(d.n, opt.AsOf)
		}
		return t.list(scope, opt, func(n node) (bool, error) {
			return add(n, n.Path, glob == nil || glob.MatchString(n.Path))
		})
	})
	return page, err
}

// list visits what is in a folder and inside a scope.
func (t *tree) list(scope string, opt api.ListOptions, visit func(node) (bool, error)) error {
	top := node{Entry: api.Entry{ID: api.RootID, Kind: api.Folder}}
	if opt.Folder != "" {
		n, ok, err := t.find(opt.Folder)
		if err != nil {
			return err
		}
		if !ok || n.Kind != api.Folder || !names.Within(opt.Folder, scope) && !names.Within(scope, opt.Folder) {
			return notFound()
		}
		top = n
	}
	after := opt.Cursor
	if !names.Within(top.Path, scope) {
		n, ok, err := t.find(scope)
		if err != nil || !ok {
			return err
		}
		if above, _ := names.Split(scope); !opt.Recursive && above != top.Path {
			return nil
		}
		if after < n.Path {
			after = ""
			if more, err := visit(n); err != nil || !more {
				return err
			}
		}
		if !opt.Recursive || n.Kind != api.Folder {
			return nil
		}
		top = n
	}
	if after == top.Path {
		after = ""
	} else if after != "" && top.Path != "" {
		rest, inside := strings.CutPrefix(after, top.Path+"/")
		if !inside {
			if after > top.Path+"/" {
				return nil
			}
			rest = ""
		}
		after = rest
	}
	// A simple substring glob needs metadata only in batches with a
	// possible match. Every name still counts against the scan limit.
	var contains string
	if opt.Recursive && t.seq == forever && t.under == nil && t.err == nil {
		body, left := strings.CutPrefix(opt.Glob, "*")
		body, right := strings.CutSuffix(body, "*")
		if left && right && !strings.ContainsAny(body, "*/?[") {
			contains = body
		}
	}
	_, err := t.walkMatching(top, after, opt.Recursive, contains, visit)
	return err
}

func (a access) trash(opt api.ListOptions, glob *regexp.Regexp, add func(node, string, bool) (bool, error)) error {
	after, id, _ := strings.Cut(opt.Cursor, "\x00")
	t := a.tree
	if opt.AsOf > 0 && opt.AsOf < a.seq {
		t = t.q.tree(t.drive, opt.AsOf)
	}
	if t.err != nil {
		return t.err
	}
	if after == "" && id != "" {
		n, _, err := t.stored(id)
		if err != nil {
			return err
		}
		after = n.Path
	}
	one := func(index, when string) string {
		return `SELECT ` + nodeColumns + ` FROM changes c INDEXED BY ` + index + nodeJoin + `WHERE c.drive = ? AND (c.path, c.id) > (?, ?) AND c.deleted = 1 AND` + when
	}
	then := isNow + `AND c.seq <= ? UNION ALL ` + one(`changes_trash_then`, ` c.until < 9223372036854775807 AND c.seq <= ? AND c.until > ? `)
	text, args := one(`changes_trash`, isNow), []any{t.drive, after, id}
	if t.seq != forever {
		text, args = one(`changes_trash`, then), []any{t.drive, after, id, t.seq, t.drive, after, id, t.seq, t.seq}
	}
	if below := t.under; below != nil {
		text = text + ` UNION ALL SELECT * FROM (` + one(`changes_trash`, then) + `) b WHERE NOT EXISTS (SELECT 1 FROM changes o INDEXED BY changes_id WHERE o.drive = ? AND o.id = b.id AND o.seq <= ?)`
		args = append(args, below.drive, after, id, below.seq, below.drive, after, id, below.seq, below.seq, t.drive, t.seq)
	}
	return t.q.each(text+` ORDER BY 12, 1`, args,
		func(rows *sql.Rows) (bool, error) {
			n, err := scanNode(rows)
			if err != nil {
				return false, err
			}
			seen, err := n.Rev > a.start, error(nil)
			if seen {
				seen, err = a.sawDeleted(n)
			}
			if err != nil {
				return false, err
			}
			key := ""
			if seen {
				key = n.Path + "\x00" + n.ID
				if a.folder != "" {
					// This row is itself the deletion. Its current ancestor
					// may have changed since then, including by a restore.
					st, err := a.story(n.Rev)
					if err != nil {
						return false, err
					}
					if st != nil && st.gone[n.ID] != "" && st.gone[n.ID] != n.Path {
						key, n.Path = "\x00"+n.ID, st.gone[n.ID]
					}
				}
			}
			return add(n, key, seen && names.Within(n.Path, opt.Folder) && (glob == nil || glob.MatchString(n.Path)))
		})
}

// version finds one revision of an entry, whoever may see it.
func (q *conn) version(drive int64, id string, rev int64) (node, bool, error) {
	if drive < 0 {
		f, err := q.fork(drive)
		if err != nil {
			return node{}, false, err
		}
		if rev <= f.seq {
			n, ok, err := q.version(f.parent, id, rev)
			if err != nil || !ok || n.until <= f.seq {
				return n, ok, err
			}
			n.until = forever
			_, err = q.get(`SELECT seq FROM changes INDEXED BY changes_id WHERE drive = ? AND id = ? ORDER BY seq LIMIT 1`, []any{drive, id}, &n.until)
			return n, true, err
		}
	}
	return q.node(`SELECT `+nodeColumns+` FROM changes c INDEXED BY changes_id`+nodeJoin+
		`WHERE c.drive = ? AND c.id = ? AND c.seq = ? AND c.until > c.seq`, drive, id, rev)
}

// revision finds a version that this caller could see while it was current, of
// an entry that is inside or was when it went away. A file that moves into a
// shared folder does not bring its past along, and one that moves out is gone.
func (sc *scope) revision(id string, rev int64) (node, error) {
	t := sc.t
	p, died, err := t.last(id)
	if err != nil {
		return node{}, err
	}
	if ok, err := sc.has(id, p, died); err != nil {
		return node{}, err
	} else if !ok || died != 0 && rev == 0 {
		return node{}, notFound()
	}
	if p, err = sc.lastPath(id, p, died); err != nil {
		return node{}, err
	}
	if rev == 0 {
		n, _, err := t.stored(id)
		if err != nil {
			return node{}, err
		}
		n.Path = p
		return n, nil
	}
	// last may have loaded this revision. Reuse only the stored row,
	// never an edit from the running commit.
	n, ok := t.known[id]
	if !ok || n.Rev != rev || rev <= 0 || t.seq != forever || t.under != nil {
		n, ok, err = t.q.version(t.drive, id, rev)
		if err != nil {
			return node{}, err
		}
	}
	if !ok || n.Deleted {
		return node{}, notFound()
	}
	if ok, err := sc.sawVersion(n, died); err != nil {
		return node{}, err
	} else if !ok {
		return node{}, notFound()
	}
	n.Path = p
	return n, nil
}

// sawVersion reports whether a version was inside the scope when it began or
// when it ended, for an entry inside the scope that went away in the seq died, or did not.
func (sc *scope) sawVersion(n node, died int64) (bool, error) {
	if n.until <= sc.start {
		return false, nil
	}
	if sc.folder == "" || n.until == forever && died == 0 {
		return true, nil
	}
	end := n.until - 1
	if died > 0 {
		end = min(end, died-1)
	}
	for _, seq := range []int64{n.Rev, end} {
		p, _, err := sc.t.q.tree(sc.t.drive, seq).path(n.ID)
		if err != nil {
			return false, err
		}
		if ok, err := sc.saw(p, seq); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

func (d *Drive) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	d.s.touch()
	var m api.Manifest
	err := d.view(ctx, func(a access) error {
		n, err := a.revision(id, rev)
		if err != nil {
			return err
		}
		if n.Kind != api.File {
			return api.Errorf(api.CodeInvalid, "%s is a folder.", n.Path)
		}
		m.Entry = n.Entry
		if err := a.veil(&m.Entry); err != nil {
			return err
		}
		m.Blocks, err = a.tree.q.fileBlocks(n.CID, n.Size)
		return err
	})
	return m, err
}

var emptyCID = api.ContentID(0, nil)

// fileBlocks uses the stored file size. For a single block the CID is
// already its hash, so there is no block list to look up.
func (q *conn) fileBlocks(cid string, size int64) ([]string, error) {
	if size > 0 && size <= api.BlockSize && cid != "" && cid != emptyCID {
		return []string{cid}, nil
	}
	return q.blocksOf(cid)
}

// blocksOf returns the blocks of content by its cid.
func (q *conn) blocksOf(cid string) ([]string, error) {
	blocks := []string{}
	if cid == "" || cid == emptyCID {
		return blocks, nil
	}
	var list []byte
	if ok, err := q.get(`SELECT blocks FROM contents WHERE cid = ?`, []any{raw(cid)}, &list); err != nil {
		return nil, err
	} else if !ok {
		return []string{cid}, nil
	}
	for hash := range slices.Chunk(list, sha256.Size) {
		blocks = append(blocks, hex.EncodeToString(hash))
	}
	return blocks, nil
}

// holds reports whether this caller may use a block: it sent the block, or can
// see it in a file. It must answer the same whether the block is missing or only hidden.
func (sc *scope) holds(holder, hash string) (bool, error) {
	q, drive := sc.t.q, sc.t.drive
	below := drive
	if drive < 0 {
		f, err := q.fork(drive)
		if err != nil {
			return false, err
		}
		below = f.parent
	}
	var one int
	if ok, err := q.get(`SELECT 1 FROM uploads WHERE hash = ? AND drive IN (?, ?) AND holder = ?`, []any{raw(hash), drive, below, holder}, &one); err != nil || ok {
		return ok, err
	}
	return sc.shows(hash)
}

// shows reports whether the caller can see a block in a file.
func (sc *scope) shows(hash string) (bool, error) {
	q, drive := sc.t.q, sc.t.drive
	below := drive
	if drive < 0 {
		f, err := q.fork(drive)
		if err != nil {
			return false, err
		}
		below = f.parent
	}
	var one int
	if sc.folder == "" {
		if ok, err := q.get(`SELECT 1 FROM uses WHERE block = (SELECT n FROM blocks WHERE hash = ?) AND drive = ? LIMIT 1`, []any{raw(hash), drive}, &one); err != nil || ok || drive > 0 {
			return ok, err
		}
	}
	var ids []string
	if err := q.each(`SELECT DISTINCT id FROM uses WHERE block = (SELECT n FROM blocks WHERE hash = ?) AND drive IN (?, ?)`, []any{raw(hash), drive, below}, func(rows *sql.Rows) (bool, error) {
		var id string
		err := rows.Scan(&id)
		ids = append(ids, id)
		return true, err
	}); err != nil {
		return false, err
	}
	for _, id := range ids {
		if ok, err := sc.showsBlock(id, raw(hash)); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

// showsBlock reports whether a version of the entry that the caller may read has the block.
func (sc *scope) showsBlock(id string, hash []byte) (bool, error) {
	p, died, err := sc.t.last(id)
	if err != nil {
		return false, err
	}
	if ok, err := sc.has(id, p, died); err != nil || !ok {
		return false, err
	}
	spans, err := sc.t.q.spans(sc.t.drive, 0, forever)
	if err != nil {
		return false, err
	}
	var versions []node
	for _, span := range slices.Backward(spans) {
		if err := sc.t.q.each(`SELECT `+nodeColumns+`, COALESCE(b.blocks, c.cid) FROM changes c INDEXED BY changes_id`+nodeJoin+
			`LEFT JOIN contents b ON b.cid = c.cid WHERE c.drive = ? AND c.id = ? AND c.seq <= ? AND c.until > c.seq AND c.deleted = 0 ORDER BY c.seq DESC`,
			[]any{span.drive, id, span.upTo}, func(rows *sql.Rows) (bool, error) {
				var list []byte
				n, err := scanNode(rows, &list)
				for block := range slices.Chunk(list, sha256.Size) {
					if bytes.Equal(block, hash) {
						versions = append(versions, n)
						break
					}
				}
				return true, err
			}); err != nil {
			return false, err
		}
	}
	for _, n := range versions {
		if sc.t.under != nil { // it may have ended in the draft
			if n, _, err = sc.t.q.version(sc.t.drive, id, n.Rev); err != nil {
				return false, err
			}
		}
		if ok, err := sc.sawVersion(n, died); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

func badHash() error {
	return api.Errorf(api.CodeInvalid, "Block hashes are 64 lowercase hex characters.")
}

func (d *Drive) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	d.s.touch()
	if !api.ValidHash(hash) {
		return nil, badHash()
	}
	var size int64
	var data []byte
	err := d.view(ctx, func(a access) error {
		if ok, err := a.mayRead(hash); err != nil {
			return err
		} else if !ok {
			return notFound()
		}
		// Return the size for an external block, its bytes for an inline block,
		// or NULL when the inline bytes are missing or incomplete.
		const block = `SELECT CASE WHEN b.size > ?1 THEN b.size
			WHEN length(s.data) = b.size THEN CAST(s.data AS BLOB) END AS value
			FROM blocks b LEFT JOIN small s ON s.block = CASE WHEN b.size <= ?1 THEN b.n END
			WHERE b.hash = ?`
		var value any
		if ok, err := a.tree.q.get(block, []any{api.MaxInline, raw(hash)}, &value); err != nil {
			return err
		} else if !ok {
			return notFound()
		}
		switch v := value.(type) {
		case int64:
			size = v
		case []byte:
			size, data = int64(len(v)), v
		default:
			return api.Errorf(api.CodeInternal, "The server lost part of that file. Send the file again to repair it.")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if offset < 0 || offset > size {
		return nil, api.Errorf(api.CodeInvalid, "That range is outside the block.")
	}
	if length < 0 || length > size-offset {
		length = size - offset
	}
	if size <= api.MaxInline {
		return io.NopCloser(bytes.NewReader(data[offset : offset+length])), nil
	}
	r, err := d.s.blobs.Get(ctx, hash, offset, length)
	if err != nil {
		return nil, d.s.fault(err)
	}
	return r, nil
}

func (d *Drive) MissingBlocks(ctx context.Context, hashes []string) ([]string, error) {
	missing := []string{}
	err := d.view(ctx, func(a access) error {
		asked := map[string]bool{}
		for i, hash := range hashes {
			if !api.ValidHash(hash) {
				return badHash()
			}
			if asked[hash] {
				continue
			}
			asked[hash] = true
			if i%256 == 0 && ctx.Err() != nil {
				return ctx.Err()
			}
			ok, err := a.holds(a.holder, hash)
			if err == nil && ok {
				var lost bool
				lost, err = a.tree.q.lost(hash)
				ok = !lost
			}
			if err != nil {
				return err
			} else if !ok {
				missing = append(missing, hash)
			}
		}
		return nil
	})
	return missing, err
}

func (d *Drive) PutBlock(ctx context.Context, hash string, data []byte) error {
	if len(data) == 0 || len(data) > api.BlockSize || api.HashBlock(data) != hash {
		return api.Errorf(api.CodeInvalid, "The block does not match its hash or is too long.")
	}
	var holder, user string
	var whole bool
	if err := d.view(ctx, func(a access) error {
		if !a.write {
			return api.Errorf(api.CodeForbidden, "This access is read only.")
		}
		holder, user, whole = a.holder, a.actor.User, a.scope.folder == ""
		return nil
	}); err != nil {
		return err
	}
	return d.s.keep(ctx, d.n, holder, user, hash, data, whole, func(q *conn) (bool, error) {
		a, err := d.access(q)
		if err != nil {
			return false, err
		}
		return a.knows(a.holder, hash)
	})
}
