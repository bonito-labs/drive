package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
	"github.com/bonito-labs/drive/internal/rules"
)

const logColumns = nodeColumns + `, c.n, c.op, c.was, c.prev, k.message, k.undoes IS NOT NULL, k.time, COALESCE(k.accepted ->> '$.name', ''), k.past`

type logged struct {
	n       node
	step    int64 // its place in the commit
	op      api.OpKind
	was     string
	prev    int64
	message string
	undo    bool
	single  bool // the only change in its commit, when checked
	time    int64
	draft   string
	past    *api.Past
}

func scanLogged(rows *sql.Rows, checkSingle bool, extra ...any) (logged, error) {
	var r logged
	var err error
	var past []byte
	dest := []any{&r.step, &r.op, &r.was, &r.prev, &r.message, &r.undo, &r.time, &r.draft, &past, &r.single}
	if !checkSingle {
		dest = dest[:len(dest)-1]
	}
	r.n, err = scanNode(rows, append(dest, extra...)...)
	if err == nil && past != nil {
		err = json.Unmarshal(past, &r.past)
	}
	return r, err
}

// shown is a change as this caller sees it.
func (sc *scope) shown(r logged) (api.Change, bool, error) {
	c, ok, err := sc.change(r)
	if ok && err == nil {
		err = sc.veil(&c.Entry)
		c.Steers = rules.Marked(c)
	}
	return c, ok, err
}

func (d *Drive) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	page := api.ChangePage{Changes: []api.Change{}}
	err := d.view(ctx, func(a access) error {
		page.Next, page.Snapshot = max(after, a.seq), a.snapshot(d.s)
		scanned, last := 0, int64(0)
		spans, err := a.tree.q.spans(d.n, after, a.seq)
		if err != nil {
			return err
		}
		for _, span := range spans {
			if page.More {
				break
			}
			if err := a.tree.q.each(`SELECT `+logColumns+` FROM changes c`+nodeJoin+`WHERE c.drive = ? AND c.seq > ? AND c.seq <= ? ORDER BY c.seq, c.n`, []any{span.drive, span.after, span.upTo},
				func(rows *sql.Rows) (bool, error) {
					r, err := scanLogged(rows, false)
					if err != nil {
						return false, err
					}
					if r.n.Rev != last && (len(page.Changes) >= pageLimit(limit) || scanned >= maxScan) {
						page.Next, page.More = last, true
						return false, ctx.Err()
					}
					scanned, last = scanned+1, r.n.Rev
					c, ok, err := a.shown(r)
					if ok {
						page.Changes = append(page.Changes, c)
					}
					return true, err
				}); err != nil {
				return err
			}
		}
		return a.quiet(page.Changes, map[int64]bool{})
	})
	return page, err
}

func (d *Drive) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	d.s.touch()
	if opt.ForWriters {
		if page, ok, err := d.writers(ctx, opt, maxWriterScan); ok || err != nil {
			return page, err
		}
	}
	return d.history(ctx, opt, opt.ID == "" && opt.Session == "" && opt.User == "")
}

// Only folder stale scans pay for these indexed comparisons. The previous
// revision can be on the parent drive of a draft. NULL means it did not
// match. False means it matched but another step wrote different bytes,
// possibly outside the path filter or the caller's grant.
const writerColumns = `, CASE WHEN c.op = 'put' AND c.prev > 0 AND EXISTS (
	SELECT 1 FROM changes p INDEXED BY changes_id
	WHERE p.drive = CASE WHEN c.prev <= ? THEN ? ELSE c.drive END
	AND p.id = c.id AND p.seq = c.prev AND p.until > p.seq AND p.deleted = 0 AND p.cid = c.cid
) THEN NOT EXISTS (
	SELECT 1 FROM changes x INDEXED BY changes_id
	WHERE x.drive = c.drive AND x.id = c.id AND x.seq = c.seq AND x.deleted = 0 AND x.cid <> c.cid
) END, k.reads IS NOT NULL, CASE WHEN c.op = 'put' AND c.prev > 0 THEN EXISTS (
	SELECT 1 FROM changes x INDEXED BY changes_id
	WHERE x.drive = c.drive AND x.id = c.id AND x.seq = c.seq
	AND (x.op = 'restore' OR (? AND x.op = 'move'))
) ELSE 0 END`

// history can look for the entries that a path, or the caller's folder, is about first.
func (d *Drive) history(ctx context.Context, opt api.HistoryOptions, byEntry bool) (api.ChangePage, error) {
	where, path := "", ""
	var args []any
	from := ` FROM changes c` + nodeJoin
	// Order by the table that is read first, or SQLite sorts every match for each page.
	order := ` ORDER BY c.seq DESC, c.n DESC`
	switch {
	case opt.ID != "":
		from = ` FROM changes c INDEXED BY changes_id` + nodeJoin
	case opt.Session != "":
		from = ` FROM commits k INDEXED BY commits_session CROSS JOIN changes c ON c.drive = k.drive AND c.seq = k.seq `
		order = ` ORDER BY k.seq DESC, c.n DESC`
	case opt.User != "":
		from = ` FROM commits k INDEXED BY commits_user CROSS JOIN changes c ON c.drive = k.drive AND c.seq = k.seq `
		order = ` ORDER BY k.seq DESC, c.n DESC`
	}
	if opt.ID != "" {
		args = append(args, opt.ID)
	}
	if opt.Session != "" {
		where, args = where+" AND k.session = ? AND k.session <> ''", append(args, opt.Session)
	}
	if opt.User != "" {
		where, args = where+" AND k.user = ?", append(args, opt.User)
	}
	if t := opt.Until; t != nil {
		// UnixNano wraps outside the range of the stored clock.
		switch {
		case t.Before(time.Unix(0, math.MinInt64)):
			where += " AND 0"
		case !t.After(time.Unix(0, math.MaxInt64)):
			where, args = where+" AND k.time <= ?", append(args, t.UnixNano())
		}
	}
	if opt.Path != "" {
		p, err := names.Clean(opt.Path)
		if err != nil {
			return api.ChangePage{}, err
		}
		below, end := p+"/", p+"0"
		where += " AND (c.path = ? OR c.path >= ? AND c.path < ? OR c.op = 'move' AND (c.was = ? OR c.was >= ? AND c.was < ?)"
		args = append(args, p, below, end, p, below, end)
		path = p
	}
	page := api.ChangePage{Changes: []api.Change{}}
	err := d.view(ctx, func(a access) error {
		// A change to a folder can be told with another path, and as one to the
		// caller's folder below it.
		folders := ""
		if a.folder != "" {
			// listAgain uses the first two steps when there are too few
			// folder changes to carry the restore and move.
			folders = " OR c.kind = 'folder' AND c.op <> 'mkdir' OR c.n < 2 AND EXISTS (SELECT 1 FROM changes WHERE drive = c.drive AND seq = c.seq AND " + isMixed + ")"
		}
		if path != "" {
			where += folders + ")"
		}
		if opt.ID != "" && opt.ID == a.folder {
			where, from = " AND (c.id = ?"+folders+")"+where, ` FROM changes c`+nodeJoin
		} else if opt.ID != "" {
			where = " AND c.id = ?" + where
		}
		scanned, last := 0, int64(0)
		// Give SQLite one upper bound so it seeks straight to the page.
		upTo := a.seq
		if opt.Before > 0 {
			upTo = min(upTo, opt.Before-1)
		}
		spans, err := a.tree.q.spans(d.n, 0, upTo)
		if err != nil {
			return err
		}
		var about []string // the entries to look for in the rest of the log
		if byEntry && path != "" {
			ids, ok, err := a.tree.q.everAt(spans, path, "")
			if err != nil {
				return err
			}
			if ok && a.folder != "" && slices.Contains(ids, a.folder) {
				// The path can match the caller's folder. Include its ancestors
				// and let aboutFolder also find commits too large to tell,
				// even when none of their entries were ever under this path.
				ids, ok, err = a.tree.q.everAt(spans, path, a.folder)
				if err != nil {
					return err
				}
				if ok {
					about = ids
				}
			} else if ok {
				only, arg := oneOf(ids)
				where, args, from = only+where, append([]any{arg}, args...), ` FROM changes c INDEXED BY changes_id CROSS`+nodeJoin
			}
		}
		// For a scoped reader a visible change needs no further checks for
		// intermediate changes or hidden siblings if it is alone in its commit.
		columns := logColumns
		known := map[int64]bool{}
		scoped := a.folder != ""
		if scoped {
			columns += `, NOT EXISTS (SELECT 1 FROM changes x WHERE x.drive = c.drive AND x.seq = c.seq AND x.n <> c.n)`
		}
		var hints *writerHints
		var extra []any
		if opt.ForStale {
			page.WriterHints = true
			page.RestoreHints = true
			columns += writerColumns
			hints = &writerHints{}
			extra = []any{&hints.same, &hints.reads, &hints.restored}
		}
		look := math.MaxInt // after so many changes, look for the entries of the caller's folder
		if byEntry && path == "" && a.folder != "" {
			look = readFirst
		}
		for rest := slices.Clone(spans); len(rest) > 0 && !page.More; {
			span := rest[len(rest)-1]
			rest = rest[:len(rest)-1]
			from, where, args, order, floor := from, where, args, order, span.after
			if about != nil {
				only, more, to := a.aboutFolder(span, about)
				from, order = ` FROM commits k CROSS JOIN changes c ON c.drive = k.drive AND c.seq = k.seq `, ` ORDER BY k.seq DESC, c.n DESC`
				where, args, floor = only+where, append(more, args...), to
			}
			params := []any{span.drive, span.drive, span.upTo}
			if opt.ForStale {
				params = append([]any{span.after, spans[0].drive, scoped}, params...)
			}
			if err := a.tree.q.each(`SELECT `+columns+from+`WHERE k.drive = ? AND c.drive = ? AND c.seq <= ? `+where+order,
				append(params, args...), func(rows *sql.Rows) (bool, error) {
					r, err := scanLogged(rows, scoped, extra...)
					if err != nil {
						return false, err
					}
					if r.n.Rev != last && (len(page.Changes) >= pageLimit(opt.Limit) || scanned >= maxScan) {
						page.Next, page.More = last, true
						return false, ctx.Err()
					}
					if r.n.Rev != last && scanned >= look {
						most := look
						if look *= 5; len(page.Changes)*8 < pageLimit(opt.Limit) {
							ids, ok, err := a.tree.q.everIn(spans, "", a.folder, most)
							if err != nil {
								return false, err
							}
							if ok {
								span.upTo = last - 1
								about, rest, look = ids, append(rest, span), math.MaxInt
								return false, ctx.Err()
							}
						}
					}
					scanned, last = scanned+1, r.n.Rev
					c, ok, err := a.shown(r)
					if err != nil || !ok || opt.ID != "" && c.Entry.ID != opt.ID {
						return true, err
					}
					if path != "" && !names.Within(c.Entry.Path, path) && (c.From == "" || !names.Within(c.From, path)) {
						return true, nil
					}
					if hints != nil && c.Kind == api.OpPut {
						if err := hints.set(a.scope, span.drive, &c); err != nil {
							return false, err
						}
					}
					if r.single {
						known[c.Seq] = false
					}
					page.Changes = append(page.Changes, c)
					return true, nil
				}); err != nil {
				return err
			}
			if !page.More && floor > span.after {
				page.Next, page.More = floor+1, true
			}
		}
		if opt.ForUndo && opt.ID != "" && a.write && d.n > 0 && len(page.Changes) > 0 {
			c := &page.Changes[0]
			if c.Entry.Kind == api.File && c.PrevRev == 0 && !c.Entry.Deleted {
				shared, err := a.tree.q.sharedCreate(d.n, c.Entry)
				if err != nil {
					return err
				}
				if shared {
					// A folder above the creation may have left this grant.
					p, _, err := a.tree.last(opt.ID)
					if err != nil {
						return err
					}
					c.SharedCreate = p != "" && a.sees(p)
				}
			}
		}
		return a.quiet(page.Changes, known)
	})
	return page, err
}

type writerHints struct {
	same     sql.NullBool
	reads    bool
	restored bool
	// History keeps a commit together. Check its reads once for all its puts.
	checked int64
	visible bool
}

func (h *writerHints) set(sc *scope, drive int64, c *api.Change) error {
	c.Restored = h.restored
	if sc.folder != "" && h.restored {
		restored, err := sc.visibleRestore(drive, *c)
		if err != nil {
			return err
		}
		c.Restored = restored
	}
	c.SameContent = h.same.Bool
	if sc.folder != "" && h.same.Valid {
		kept, err := sc.keptBytes(drive, *c, h.same.Bool)
		if err != nil {
			return err
		}
		c.SameContent = kept
	}
	if !h.reads || c.Entry.Actor.Kind != api.DeviceToken || c.Entry.Actor.Session != "" {
		return nil
	}
	if sc.folder == "" {
		c.DeviceReads = true
		return nil
	}
	if h.checked != c.Seq {
		visible, err := sc.hasVisibleRead(drive, c.Seq)
		if err != nil {
			return err
		}
		h.checked, h.visible = c.Seq, visible
	}
	c.DeviceReads = h.visible
	return nil
}

// A folder move may put a restore outside the path filter. Only the
// caller's view of the commit can distinguish a restore from a private
// step, or a move into the grant that looks like a restore.
func (sc *scope) visibleRestore(drive int64, c api.Change) (bool, error) {
	st, err := sc.story(c.Seq)
	if err != nil || st == nil || st.lost {
		return false, err
	}
	restored := false
	err = sc.t.q.each(`SELECT n FROM changes INDEXED BY changes_id
		WHERE drive = ? AND id = ? AND seq = ? AND op IN ('restore', 'move')`,
		[]any{drive, c.Entry.ID, c.Seq}, func(rows *sql.Rows) (bool, error) {
			var n int64
			if err := rows.Scan(&n); err != nil {
				return false, err
			}
			restored = st.tells[n].kind == api.OpRestore
			return !restored, nil
		})
	return restored, err
}

// A folder reader must be able to see the predecessor. A rewrite while
// the entry was outside the grant must not change the answer either.
func (sc *scope) keptBytes(drive int64, c api.Change, same bool) (bool, error) {
	if _, err := sc.revision(c.Entry.ID, c.PrevRev); err != nil {
		if api.CodeOf(err) == api.CodeNotFound {
			return false, nil
		}
		return false, err
	}
	if same {
		return true, nil
	}
	st, err := sc.story(c.Seq)
	if err != nil || st == nil || st.lost {
		return false, err
	}
	kept := true
	err = sc.t.q.each(`SELECT n FROM changes INDEXED BY changes_id
		WHERE drive = ? AND id = ? AND seq = ? AND deleted = 0 AND cid <> ?`,
		[]any{drive, c.Entry.ID, c.Seq, raw(c.Entry.CID)}, func(rows *sql.Rows) (bool, error) {
			var n int64
			if err := rows.Scan(&n); err != nil {
				return false, err
			}
			kind := st.tells[n].kind
			kept = kind == "" || kind == api.OpDelete
			return kept, nil
		})
	return kept, err
}

// Do not reveal even the presence of reads outside a folder grant.
func (sc *scope) hasVisibleRead(drive, seq int64) (bool, error) {
	if st, err := sc.story(seq); err != nil || st != nil && st.lost {
		return false, err
	}
	var data []byte
	if _, err := sc.t.q.get(`SELECT reads FROM commits WHERE drive = ? AND seq = ?`, []any{drive, seq}, &data); err != nil {
		return false, err
	}
	reads, err := sc.visibleReads(data)
	return len(reads) != 0, err
}

func (sc *scope) visibleReads(data []byte) ([]api.Read, error) {
	if data == nil {
		return nil, nil
	}
	var reads []api.Read
	if err := json.Unmarshal(data, &reads); err != nil {
		return nil, err
	}
	return sc.visible(reads)
}

// CommitAt describes a commit if the caller can see any of its changes.
func (d *Drive) CommitAt(ctx context.Context, seq int64) (api.Commit, error) {
	c := api.Commit{Seq: seq}
	err := d.view(ctx, func(a access) error {
		seen := false
		drive, err := a.tree.q.driveAt(d.n, seq)
		if err != nil {
			return err
		}
		if err := a.tree.q.each(`SELECT `+logColumns+` FROM changes c`+nodeJoin+`WHERE c.drive = ? AND c.seq = ? ORDER BY c.n`, []any{drive, seq},
			func(rows *sql.Rows) (bool, error) {
				r, err := scanLogged(rows, false)
				if err != nil {
					return false, err
				}
				c.Actor, c.Message, c.Past, c.Time = r.n.Actor, r.message, r.past, time.Unix(0, r.time).UTC()
				_, seen, err = a.shown(r)
				return !seen, err
			}); err != nil {
			return err
		}
		if !seen {
			return notFound()
		}
		if a.folder != "" {
			if st, err := a.story(seq); err != nil {
				return err
			} else if st != nil && st.lost {
				c.Message, c.Past = "", nil
				return nil
			}
		}
		var reads, undoes, accepted []byte
		if _, err := a.tree.q.get(`SELECT reads, undoes, accepted FROM commits WHERE drive = ? AND seq = ?`, []any{drive, seq}, &reads, &undoes, &accepted); err != nil {
			return err
		}
		if accepted != nil {
			if err := json.Unmarshal(accepted, &c.Accepted); err != nil {
				return err
			}
		}
		if undoes != nil {
			if err := json.Unmarshal(undoes, &c.Undoes); err != nil {
				return err
			}
		}
		if a.folder != "" {
			var seen []int64
			for _, n := range c.Undoes {
				if ok, err := a.seesCommit(n); err != nil {
					return err
				} else if ok {
					seen = append(seen, n)
				}
			}
			c.Undoes = seen
		}
		if c.Reads, err = a.visibleReads(reads); err != nil {
			return err
		}
		hidden, err := a.hidden(seq)
		if hidden {
			if c.Message, c.Past = "", nil; c.Accepted != nil {
				c.Accepted = &api.Accepted{By: c.Accepted.By}
			}
		}
		return err
	})
	if err != nil {
		return api.Commit{}, err
	}
	return c, nil
}

// changesOf calls fn with each change of a commit and whether this caller sees it.
func (sc *scope) changesOf(seq int64, fn func(seen bool) bool) error {
	drive, err := sc.t.q.driveAt(sc.t.drive, seq)
	if err != nil {
		return err
	}
	return sc.t.q.each(`SELECT `+logColumns+` FROM changes c`+nodeJoin+`WHERE c.drive = ? AND c.seq = ? ORDER BY c.n`, []any{drive, seq},
		func(rows *sql.Rows) (bool, error) {
			r, err := scanLogged(rows, false)
			if err != nil {
				return false, err
			}
			_, seen, err := sc.shown(r)
			return fn(seen), err
		})
}

// seesCommit reports whether a commit changed something this caller sees.
func (sc *scope) seesCommit(seq int64) (seen bool, err error) {
	err = sc.changesOf(seq, func(s bool) bool { seen = s; return !s })
	return seen, err
}

// hidden reports whether a commit also changed something this caller cannot
// see. Its message may tell what.
func (sc *scope) hidden(seq int64) (bool, error) {
	if sc.folder == "" {
		return false, nil
	}
	found := false
	err := sc.changesOf(seq, func(seen bool) bool {
		found = found || !seen
		return !found
	})
	return found, err
}

// quiet takes out the messages of commits that this caller sees only in part,
// and what they came from.
func (sc *scope) quiet(changes []api.Change, known map[int64]bool) error {
	if sc.folder == "" {
		return nil
	}
	for i, c := range changes {
		if c.Message == "" && c.Draft == "" && c.Past == nil {
			continue
		}
		hidden, ok := known[c.Seq]
		if !ok {
			var err error
			if hidden, err = sc.hidden(c.Seq); err != nil {
				return err
			}
			known[c.Seq] = hidden
		}
		if hidden {
			changes[i].Message, changes[i].Draft, changes[i].Past = "", "", nil
		}
	}
	return nil
}

// visible keeps the reads this caller can see, once each.
func (sc *scope) visible(reads []api.Read) ([]api.Read, error) {
	var kept []api.Read
	had := map[api.Read]bool{}
	for _, r := range reads {
		if r.Rev == 0 || had[r] {
			continue
		}
		had[r] = true
		n, err := sc.revision(r.ID, r.Rev)
		if err != nil {
			if api.CodeOf(err) == api.CodeNotFound {
				continue
			}
			return nil, err
		}
		if n.Kind == api.File {
			kept = append(kept, r)
		}
	}
	return kept, nil
}

// changedInside reports whether a folder or anything in it changed after a seq,
// wherever the folder was at the time. What the running commit does does not count.
func (c *commit) changedInside(folder string, after int64) (bool, error) {
	upTo := c.seq - 1
	for upTo > after {
		then := c.t.tree(c.drive, upTo)
		n, ok, err := then.stored(folder)
		if err != nil || !ok {
			return false, err
		}
		if n.Rev > after {
			return true, nil
		}
		inside, err := newScope(then, folder)
		if err != nil {
			return true, nil // it was gone for a while
		}
		var one int
		p, below, end := inside.path, inside.path+"/", inside.path+"0"
		spans, err := c.t.spans(c.drive, max(after, inside.since-1), upTo)
		if err != nil {
			return false, err
		}
		for _, span := range spans {
			if found, err := c.t.get(`SELECT 1 FROM changes WHERE drive = ? AND seq > ? AND seq <= ? AND (path = ? OR path >= ? AND path < ? OR was = ? OR was >= ? AND was < ?) LIMIT 1`,
				[]any{span.drive, span.after, span.upTo, p, below, end, p, below, end}, &one); err != nil || found {
				return found, err
			}
		}
		upTo = inside.since - 1 // before a folder above it moved
	}
	return false, nil
}

// hub tells waiting clients that a drive moved, or that access changed.
type hub struct {
	mu     sync.Mutex
	drives map[int64]*topic
	access chan struct{}
	open   map[string]int // streams by token
}

type topic struct {
	seq     int64
	changed chan struct{}
	waits   chan struct{}
}

func (h *hub) init() {
	h.drives, h.access = map[int64]*topic{}, make(chan struct{})
	h.open = map[string]int{}
}

// How many streams one token can have open.
const (
	agentStreams  = 100
	deviceStreams = 5000
)

func (h *hub) enter(token string, kind api.TokenKind) (leave func(), err error) {
	most := agentStreams
	if kind == api.DeviceToken {
		most = deviceStreams
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.open[token] >= most {
		return nil, api.Errorf(api.CodeRateLimited, "This access has %d streams open. Close some, or use one for each drive.", most)
	}
	h.open[token]++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.open[token]--; h.open[token] == 0 {
			delete(h.open, token)
		}
	}, nil
}

// follow returns the newest seq it knows and channels that close when that, or access, changes.
func (h *hub) follow(drive int64) (int64, <-chan struct{}, <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.topic(drive)
	return t.seq, t.changed, h.access
}

func (h *hub) topic(drive int64) *topic {
	t, ok := h.drives[drive]
	if !ok {
		t = &topic{changed: make(chan struct{}), waits: make(chan struct{})}
		h.drives[drive] = t
	}
	return t
}

func (h *hub) held(drive int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t, ok := h.drives[drive]; ok {
		close(t.waits)
		t.waits = make(chan struct{})
	}
}

// HoldsChanged closes when something else may wait for a person than now.
func (d *Drive) HoldsChanged() <-chan struct{} {
	h := &d.s.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.topic(d.n).waits
}

func (h *hub) moved(drive, seq int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t, ok := h.drives[drive]; ok {
		t.seq = seq
		close(t.changed)
		t.changed = make(chan struct{})
	}
}

func (h *hub) accessChanged() {
	h.mu.Lock()
	defer h.mu.Unlock()
	close(h.access)
	h.access = make(chan struct{})
	// What a removed person or agent asked for is gone too.
	for _, t := range h.drives {
		close(t.waits)
		t.waits = make(chan struct{})
	}
}

// recheck is how often a stream makes sure that its token still works, for
// tokens that run out.
const recheck = 5 * time.Second

func (d *Drive) Watch(ctx context.Context, after int64) (<-chan int64, error) {
	return d.WatchRole(ctx, after, nil)
}

// WatchRole also tells an open browser to refresh its own role. A buffered
// signal coalesces changes while the stream is busy writing.
func (d *Drive) WatchRole(ctx context.Context, after int64, changedRole chan<- struct{}) (<-chan int64, error) {
	_, changed, ended := d.s.hub.follow(d.n)
	var seq int64
	var kind api.TokenKind
	var role api.Role
	if err := d.view(ctx, func(a access) error {
		seq, kind, role = a.seq, a.actor.Kind, a.role
		return nil
	}); err != nil {
		return nil, err
	}
	leave, err := d.s.hub.enter(d.by.token, kind)
	if err != nil {
		return nil, err
	}
	out := make(chan int64)
	go func() {
		defer close(out)
		defer leave()
		check := func(a access) error {
			if role != a.role {
				role = a.role
				select {
				case changedRole <- struct{}{}:
				default:
				}
			}
			return nil
		}
		tick := time.NewTicker(recheck)
		defer tick.Stop()
		for {
			var send chan int64
			if seq > after {
				send = out
			}
			select {
			case send <- seq:
				after = seq
			case <-changed:
				// A simultaneous access change still needs its own check.
				var newest int64
				newest, changed, _ = d.s.hub.follow(d.n)
				seq = max(seq, newest)
			case <-ended:
				_, _, ended = d.s.hub.follow(d.n)
				if err := d.view(ctx, check); err != nil {
					return
				}
			case <-tick.C:
				if err := d.view(ctx, check); err != nil {
					return
				}
			case <-ctx.Done():
				return
			case <-d.s.closing:
				return
			}
		}
	}()
	return out, nil
}
