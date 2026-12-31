package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

const (
	maxCopies   = 4
	copyTimeout = 2 * time.Minute
	applyWait   = 15 * time.Minute // a follower that writes a large round
	smallRound  = 16 << 20
)

// CopyOptions says how to copy to one follower. The zero value is fine.
type CopyOptions struct {
	Move      bool            // the connection goes to the server that this one moves to
	State     func(CopyState) // called after each round
	Gap       time.Duration   // between a change and the round that carries it; 500ms
	Heartbeat time.Duration   // between rounds when nothing changes; 10s
	Timeout   time.Duration   // for one message; 2 minutes
	// Step is told how far a move got: "frozen", "moved", then "led".
	Step func(string)
}

// CopyState is how far one follower is.
type CopyState struct {
	Filling  bool          `json:"filling,omitempty"`
	CaughtUp bool          `json:"caughtUp"`
	Rounds   int           `json:"rounds"`
	Last     time.Time     `json:"last,omitzero"` // when the last round was applied
	Bytes    int64         `json:"bytes"`         // of that round
	Took     time.Duration `json:"took"`
	Missing  int           `json:"missing,omitempty"` // blocks that are lost here
	Through  int64         `json:"-"`                 // number of the newest large block that was sent
}

// Copy sends the database and its blocks to one follower.
type Copy struct {
	s    *Store
	opt  CopyOptions
	conn io.ReadWriteCloser
	w    *wire
	q    *conn // for snapshots; nothing else uses it
	sub  *subscriber

	after   int64 // blocks up to this number have been sent
	missing map[string]bool
	sent    time.Time // when the last round began

	mu    sync.Mutex
	state CopyState

	started atomic.Bool
	moves   chan *moveRequest
	ended   chan struct{}
}

type moveRequest struct {
	ctx  context.Context
	to   MovedTo
	done chan error
}

// NewCopy prepares a copy over conn, which Run uses and closes.
func (s *Store) NewCopy(conn io.ReadWriteCloser, opt CopyOptions) *Copy {
	if opt.Gap <= 0 {
		opt.Gap = 500 * time.Millisecond
	}
	if opt.Heartbeat <= 0 {
		opt.Heartbeat = 10 * time.Second
	}
	if opt.Timeout <= 0 {
		opt.Timeout = copyTimeout
	}
	return &Copy{s: s, opt: opt, conn: conn, missing: map[string]bool{}, moves: make(chan *moveRequest), ended: make(chan struct{})}
}

// SendCopy keeps a follower up to date for as long as the connection lives.
func (s *Store) SendCopy(ctx context.Context, conn io.ReadWriteCloser, opt CopyOptions) error {
	return s.NewCopy(conn, opt).Run(ctx)
}

// State says how far the follower is.
func (c *Copy) State() CopyState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

func (c *Copy) step(name string) {
	if c.opt.Step != nil {
		c.opt.Step(name)
	}
}

func (c *Copy) set(fn func(*CopyState)) {
	c.mu.Lock()
	fn(&c.state)
	now := c.state
	c.mu.Unlock()
	if c.opt.State != nil {
		c.opt.State(now)
	}
}

// enter counts a running copy, so that Close waits for it.
func (s *Store) enter() (leave func(), err error) {
	s.copyMu.Lock()
	defer s.copyMu.Unlock()
	select {
	case <-s.closing:
		return nil, closed()
	default:
	}
	if s.copying >= maxCopies {
		return nil, api.Errorf(api.CodeRateLimited, "This server sends %d copies already.", maxCopies)
	}
	s.copying++
	s.copies.Add(1)
	return func() {
		s.copyMu.Lock()
		defer s.copyMu.Unlock()
		s.copying--
		s.copies.Done()
	}, nil
}

// Run copies until the connection breaks, the context ends, the server closes
// or has handed over. A Copy runs once.
func (c *Copy) Run(ctx context.Context) (err error) {
	if !c.started.CompareAndSwap(false, true) {
		return errors.New("this copy has run")
	}
	defer close(c.ended)
	defer c.conn.Close()
	if c.s.sh != nil {
		return noCopies()
	}
	if c.s.lock == nil {
		return errors.New("only the server itself can send a copy")
	}
	leave, err := c.s.enter()
	if err != nil {
		return err
	}
	defer leave()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-c.s.closing:
			cancel()
		case <-ctx.Done():
		}
	}()
	defer context.AfterFunc(ctx, func() { c.conn.Close() })()
	defer func() {
		if ctx.Err() != nil && err != nil {
			err = ctx.Err()
		}
	}()

	c.w = newWire(c.conn, c.opt.Timeout)
	var h hello
	if err := c.w.expect(mHello, &h); err != nil {
		return err
	}
	moved, err := c.s.movedRow(ctx)
	if err != nil {
		return err
	}
	if moved != nil {
		return c.afterMove(ctx, h, moved)
	}
	if h.Proto != copyProtocol {
		return c.refuse("The two servers run versions of Bonito that cannot copy to each other. Update the older one.")
	}
	if err := welcome(c.w, roundHead{Schema: len(migrations), Epoch: c.s.epoch}); err != nil {
		return err
	}

	if c.q, err = c.s.connect(-2 << 10); err != nil {
		return err
	}
	defer c.q.close()
	if err := c.s.control(ctx, func(t *txn) error {
		c.sub, err = c.s.track.join(t.conn)
		return err
	}); err != nil {
		return err
	}
	defer c.s.track.leave(c.sub)

	if h.Whole {
		// What it has stays whole: the first round brings what differs.
		c.s.track.giveBack(c.sub, pageSet{all: true})
	} else if err := c.fill(ctx); err != nil {
		return err
	}
	beat := time.NewTimer(0)
	defer beat.Stop()
	for {
		select {
		case <-c.sub.wake:
			select { // let what follows come along
			case <-time.After(c.opt.Gap):
			case <-ctx.Done():
				return ctx.Err()
			}
		case <-beat.C:
		case m := <-c.moves:
			err := c.handOver(ctx, m)
			m.done <- err
			if moved, e := c.s.movedRow(ctx); e != nil || moved != nil || errors.Is(err, errConn) {
				return errors.Join(err, e)
			}
		case <-ctx.Done():
			return ctx.Err()
		}
		if _, err := c.round(ctx, false); err != nil {
			return err
		}
		beat.Reset(min(c.opt.Heartbeat, time.Second))
	}
}

func (c *Copy) refuse(text string) error {
	c.w.say(mRefuse, reason{Text: text})
	return &CopyRefused{text}
}

// welcome introduces the leader, and waits for the follower to take it or not.
func welcome(w *wire, head roundHead) error {
	if err := w.say(mWelcome, head); err != nil {
		return err
	}
	return w.expect(mReady, nil)
}

// afterMove only repeats the order to lead, to the server that was moved to.
func (c *Copy) afterMove(ctx context.Context, h hello, moved *movedRow) error {
	if !c.opt.Move {
		c.refuse((&MovedError{moved.MovedTo}).Error())
		return &MovedError{moved.MovedTo}
	}
	select {
	case m := <-c.moves:
		var err error
		switch {
		case m.to != moved.MovedTo:
			err = fmt.Errorf("this server moved to %s already", moved.URL)
		case h.Led == moved.ID:
			c.step("led")
		default:
			if err = welcome(c.w, roundHead{Schema: len(migrations), Epoch: c.s.epoch}); err == nil {
				if err = tellToLead(c.w, moved.ID); err == nil {
					c.step("led")
				}
			}
		}
		m.done <- err
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// errConn marks what ends a copy.
var errConn = errors.New("the copy broke off")

// HandOver moves this server to the follower that the copy goes to: it waits for
// it to catch up, stops all writes, sends one last round, records that this
// server has moved and tells the other to lead. Until that record, anything that
// goes wrong lets people go on here. After it this server never leads again, and
// when the answer is lost, calling again with a new copy repeats the order.
func (s *Store) HandOver(ctx context.Context, c *Copy, to MovedTo) error {
	if s.sh != nil {
		return noCopies()
	}
	if to.URL == "" {
		return api.Errorf(api.CodeInvalid, "A move needs the address of the new server.")
	}
	m := &moveRequest{ctx: ctx, to: to, done: make(chan error, 1)}
	select {
	case c.moves <- m:
	case <-c.ended:
		return errors.New("the connection to the new server is gone")
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-m.done:
		return err
	case <-c.ended:
		select {
		case err := <-m.done:
			return err
		default:
			return errors.New("the connection to the new server is gone")
		}
	}
}

func (c *Copy) handOver(run context.Context, m *moveRequest) error {
	broke := func(err error) error { return fmt.Errorf("%w: %w", errConn, err) }
	defer context.AfterFunc(m.ctx, func() { c.conn.Close() })()
	for { // catch up while people keep working
		applied, err := c.round(run, true)
		if err != nil {
			return broke(err)
		}
		if applied && c.State().CaughtUp {
			break
		}
		if m.ctx.Err() != nil {
			return broke(m.ctx.Err())
		}
	}
	row := movedRow{MovedTo: m.to, ID: newID("mov"), Until: c.s.now().Add(freezeLife).UTC()}
	value, err := json.Marshal(row)
	if err != nil {
		return err
	}
	if err := c.s.write(m.ctx, func(t *txn) error {
		return t.exec(`INSERT INTO meta (key, value) VALUES ('freeze', ?)`, value)
	}); err != nil {
		return err
	}
	c.step("frozen")
	moved := false
	defer func() {
		if !moved {
			if err := c.s.control(context.Background(), func(t *txn) error {
				return t.exec(`DELETE FROM meta WHERE key = 'freeze' AND value = ?`, value)
			}); err != nil {
				c.s.log.Error("a move that failed could not be undone; writes wait until its time is up", "error", err)
			}
		}
	}()
	ctx, cancel := context.WithDeadline(m.ctx, time.Now().Add(freezeLife))
	defer cancel()
	defer context.AfterFunc(ctx, func() { c.conn.Close() })()
	for applied := false; !applied; {
		if applied, err = c.round(run, true); err != nil {
			return broke(err)
		}
		if ctx.Err() != nil {
			return broke(ctx.Err())
		}
	}
	final := row
	final.Until = time.Time{}
	done, err := json.Marshal(final)
	if err != nil {
		return err
	}
	if err := c.s.control(ctx, func(t *txn) error {
		n, err := t.run(`DELETE FROM meta WHERE key = 'freeze' AND value = ?`, value)
		if err != nil {
			return err
		}
		if n != 1 || c.s.now().After(row.Until) {
			return api.Errorf(api.CodeUnavailable, "The move took too long, so it did not happen. Try again.")
		}
		t.onCommit(c.s.hub.accessChanged)
		return t.exec(`INSERT INTO meta (key, value) VALUES ('moved', ?)`, done)
	}); err != nil {
		// Whether it is recorded decides, not what the write said.
		if now, e := c.s.movedRow(context.Background()); e != nil || now == nil {
			return err
		}
	}
	moved = true
	c.step("moved")
	if err := tellToLead(c.w, row.ID); err != nil {
		return broke(fmt.Errorf("this server has moved, but the new one has not answered yet: %w", err))
	}
	c.step("led")
	return nil
}

// fill sends the pieces of the database that differ, each read on its own.
// They do not fit together; whatever changed since it was read is in the set.
func (c *Copy) fill(ctx context.Context) error {
	c.set(func(s *CopyState) { s.Filling = true })
	hashes, err := c.want()
	if err != nil {
		return err
	}
	var head roundHead
	if err := c.snapshot(func() error { head, err = c.head(); return err }); err != nil {
		return err
	}
	head.Fill = true
	if err := c.w.say(mRound, head); err != nil {
		return err
	}
	if err := c.w.expect(mReady, nil); err != nil {
		return err
	}
	sum := sha256.New()
	per := uint32(rangeBytes / head.PageSize)
	piece := make([]byte, 0, rangeBytes)
	for first := uint32(1); first <= head.Pages; first += per {
		if err := c.snapshot(func() error {
			var pages uint32
			if _, err := c.q.get(`PRAGMA page_count`, nil, &pages); err != nil {
				return err
			}
			piece = piece[:0]
			for pgno := first; pgno < first+per && pgno <= min(pages, head.Pages); pgno++ {
				var err error
				if piece, err = c.page(piece, pgno, head.PageSize); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if len(piece) == 0 || same32(hashes, int(first/per), piece) {
			if err := c.w.ping(); err != nil {
				return err
			}
			continue
		}
		if err := c.sendPages(sum, first, piece); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if err := c.w.send(mEnd, sum.Sum(nil)); err != nil {
		return err
	}
	if err := c.answer(applyWait, mApplied); err != nil {
		return err
	}
	c.set(func(s *CopyState) { s.Filling = false })
	return nil
}

func (c *Copy) answer(wait time.Duration, want byte) error {
	old := c.w.timeout
	c.w.timeout = max(wait, old)
	defer func() { c.w.timeout = old }()
	kind, data, err := c.w.recv()
	if err != nil {
		return err
	}
	var r reason
	switch {
	case kind == want:
		return nil
	case (kind == mDropped || kind == mRefuse) && json.Unmarshal(data, &r) == nil:
		return &CopyRefused{r.Text}
	}
	return errProtocol
}

// want asks the follower what it has, as a hash for each range.
func (c *Copy) want() ([][32]byte, error) {
	if err := c.w.say(mWant, struct{}{}); err != nil {
		return nil, err
	}
	var all [][32]byte
	for {
		kind, data, err := c.w.recv()
		switch {
		case err != nil:
			return nil, err
		case kind == mHashesEnd:
			return all, nil
		case kind != mHashes || len(data) == 0 || len(data)%32 != 0 || len(all)+len(data)/32 > maxPages/(rangeBytes>>16):
			return nil, errProtocol
		}
		for ; len(data) > 0; data = data[32:] {
			all = append(all, [32]byte(data))
		}
	}
}

func same32(hashes [][32]byte, i int, piece []byte) bool {
	return i < len(hashes) && hashes[i] == sha256.Sum256(piece)
}

// snapshot runs fn while the copy's own connection sees one state.
func (c *Copy) snapshot(fn func() error) error {
	if err := c.q.exec("BEGIN"); err != nil {
		return err
	}
	defer c.q.exec("ROLLBACK")
	return fn()
}

func (c *Copy) head() (roundHead, error) {
	h := roundHead{Schema: len(migrations), Epoch: c.s.epoch}
	if _, err := c.q.get(`PRAGMA page_size`, nil, &h.PageSize); err != nil {
		return h, err
	}
	if _, err := c.q.get(`PRAGMA page_count`, nil, &h.Pages); err != nil {
		return h, err
	}
	_, err := c.q.get(`SELECT value FROM meta WHERE key = 'copied'`, nil, &h.Count)
	return h, err
}

func (c *Copy) page(into []byte, pgno uint32, size int) ([]byte, error) {
	var data []byte
	if _, err := c.q.get(`SELECT data FROM sqlite_dbpage WHERE pgno = ?`, []any{pgno}, &data); err != nil {
		return nil, fmt.Errorf("page %d: %w", pgno, err)
	}
	if len(data) != size { // the page that SQLite keeps for locks has none
		data = make([]byte, size)
	}
	return append(into, data...), nil
}

// sendPages sends pages that follow each other.
func (c *Copy) sendPages(sum hash.Hash, first uint32, data []byte) error {
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], first)
	sum.Write(n[:])
	sum.Write(data)
	return c.w.send(mPages, n[:], data)
}

// spool keeps the pages of a round while the snapshot that they are from ends,
// in memory or, when there are many, in a file without a name.
type spool struct {
	dir  string
	mem  []byte
	file *os.File
	n    int64
}

func (p *spool) Write(b []byte) (int, error) {
	p.n += int64(len(b))
	if p.file == nil && len(p.mem)+len(b) <= smallRound/2 {
		p.mem = append(p.mem, b...)
		return len(b), nil
	}
	if p.file == nil {
		f, err := os.CreateTemp(p.dir, "copy-*.tmp")
		if err != nil {
			return 0, err
		}
		p.file = f
		os.Remove(f.Name())
		if _, err := f.Write(p.mem); err != nil {
			return 0, err
		}
		p.mem = nil
	}
	return p.file.Write(b)
}

func (p *spool) reader() io.Reader {
	if p.file == nil {
		return bytes.NewReader(p.mem)
	}
	return io.NewSectionReader(p.file, 0, p.n)
}

func (p *spool) close() {
	if p.file != nil {
		p.file.Close()
		os.Remove(p.file.Name())
	}
}

type named struct {
	n    int64
	hash [32]byte
	size uint32
}

// round sends what changed since the last one. It reports whether the follower
// applied one; false without an error means that there was nothing to send, or
// that it was dropped and comes again.
func (c *Copy) round(ctx context.Context, force bool) (applied bool, err error) {
	start := time.Now()
	empty, all := c.s.track.dirty(c.sub)
	due := force || time.Since(c.sent) >= c.opt.Heartbeat
	var hashes [][32]byte
	asked := all
	if asked {
		if hashes, err = c.want(); err != nil {
			return false, err
		}
	}
	var set pageSet
	defer c.q.exec("ROLLBACK")
	// The writer holds the database here, so that no process writes between the
	// last look at the log, the snapshot and taking the set.
	if err := c.s.control(ctx, func(t *txn) error {
		if err := refuseMoved(t.conn); err != nil {
			return err
		}
		if err := c.q.exec("BEGIN"); err != nil {
			return err
		}
		var one int
		if _, err := c.q.get(`SELECT 1 FROM sqlite_schema LIMIT 1`, nil, &one); err != nil {
			return err
		}
		set = c.s.track.take(c.sub)
		return nil
	}); err != nil {
		return false, err
	}
	defer func() {
		if !applied {
			c.s.track.giveBack(c.sub, set)
		}
	}()
	// Nothing changed, unless another process wrote and the writer saw it now.
	if empty && set.empty() && !due {
		return false, nil
	}
	if set.all && !asked {
		return false, nil // ask what the follower has first
	}
	c.sent = start
	head, err := c.head()
	if err != nil {
		return false, err
	}

	pages := &spool{dir: c.s.dir}
	defer pages.close()
	// Records in the spool: the first page, the number of bytes, the pages.
	var run []byte
	var first, next uint32
	flush := func() error {
		if len(run) == 0 {
			return nil
		}
		var h [8]byte
		binary.BigEndian.PutUint32(h[:], first)
		binary.BigEndian.PutUint32(h[4:], uint32(len(run)))
		if _, err := pages.Write(h[:]); err != nil {
			return err
		}
		_, err := pages.Write(run)
		run = run[:0]
		return err
	}
	put := func(pgno uint32, data []byte) error {
		if pgno != next || len(run)+len(data) > pageRun {
			if err := flush(); err != nil {
				return err
			}
			first, next = pgno, pgno
		}
		run = append(run, data...)
		next += uint32(len(data) / head.PageSize)
		return nil
	}
	per := uint32(rangeBytes / head.PageSize)
	if set.all {
		piece := make([]byte, 0, rangeBytes)
		for at := uint32(1); at <= head.Pages; at += per {
			piece = piece[:0]
			for pgno := at; pgno < at+per && pgno <= head.Pages; pgno++ {
				if piece, err = c.page(piece, pgno, head.PageSize); err != nil {
					return false, err
				}
			}
			if err := c.w.ping(); err != nil {
				return false, err
			}
			if !same32(hashes, int(at/per), piece) {
				if err := put(at, piece); err != nil {
					return false, err
				}
			}
		}
	} else {
		one := make([]byte, 0, head.PageSize)
		if err := set.each(head.Pages, func(pgno uint32) error {
			if one, err = c.page(one[:0], pgno, head.PageSize); err != nil {
				return err
			}
			return put(pgno, one)
		}); err != nil {
			return false, err
		}
	}
	if err := flush(); err != nil {
		return false, err
	}

	var blocks []named
	last := c.after
	if err := c.q.each(`SELECT n, hash, size FROM blocks WHERE n > ? AND size > ? ORDER BY n`,
		[]any{c.after, api.MaxInline}, func(rows *sql.Rows) (bool, error) {
			var b named
			var h []byte
			if err := rows.Scan(&b.n, &h, &b.size); err != nil || len(h) != 32 {
				return false, errors.Join(err, errors.New("a block has a strange name"))
			}
			b.hash, last = [32]byte(h), b.n
			blocks = append(blocks, b)
			return true, ctx.Err()
		}); err != nil {
		return false, err
	}
	if err := c.q.exec("ROLLBACK"); err != nil {
		return false, err
	}

	bytes, err := c.sendRound(ctx, head, pages, blocks)
	if errors.Is(err, errDropped) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	c.after = last
	c.set(func(s *CopyState) {
		s.Rounds++
		s.Last, s.Bytes, s.Took = c.s.now().UTC(), bytes, time.Since(start)
		s.Missing, s.CaughtUp, s.Through = len(c.missing), bytes <= smallRound, last
	})
	return true, nil
}

var errDropped = errors.New("the round was dropped")

func (c *Copy) sendRound(ctx context.Context, head roundHead, pages *spool, blocks []named) (bytes int64, err error) {
	if err := c.w.say(mRound, head); err != nil {
		return 0, err
	}
	if err := c.w.expect(mReady, nil); err != nil {
		return 0, err
	}
	sum := sha256.New()
	in := pages.reader()
	data := make([]byte, pageRun)
	for {
		var h [8]byte
		if _, err := io.ReadFull(in, h[:]); err == io.EOF {
			break
		} else if err != nil {
			return 0, err
		}
		n := binary.BigEndian.Uint32(h[4:])
		if _, err := io.ReadFull(in, data[:n]); err != nil {
			return 0, err
		}
		bytes += int64(n)
		if err := c.sendPages(sum, binary.BigEndian.Uint32(h[:]), data[:n]); err != nil {
			return 0, err
		}
	}
	names := make(map[[32]byte]bool, len(blocks))
	list := make([]byte, 0, perFrame*36)
	for i, b := range blocks {
		names[b.hash] = true
		list = binary.BigEndian.AppendUint32(append(list, b.hash[:]...), b.size)
		if len(list) == cap(list) || i == len(blocks)-1 {
			sum.Write(list)
			if err := c.w.send(mNames, list); err != nil {
				return 0, err
			}
			list = list[:0]
		}
	}
	if err := c.w.send(mEnd, sum.Sum(nil)); err != nil {
		return 0, err
	}

	var need [][32]byte
	asked := map[[32]byte]bool{}
	for done := false; !done; {
		kind, data, err := c.w.recv()
		switch {
		case err != nil:
			return 0, err
		case kind == mDropped:
			var r reason
			if err := decode(data, &r); err != nil {
				return 0, err
			}
			return 0, &CopyRefused{r.Text}
		case kind == mNeedEnd:
			done = true
		case kind != mNeed || len(data) == 0 || len(data)%32 != 0 || len(need)+len(data)/32 > maxNeed:
			return 0, errProtocol
		default:
			for ; len(data) > 0; data = data[32:] {
				h := [32]byte(data)
				if asked[h] {
					return 0, errProtocol
				}
				asked[h] = true
				need = append(need, h)
			}
		}
	}
	for _, h := range need {
		kind, block, err := c.block(ctx, h, names[h])
		if err != nil {
			return 0, err
		}
		name := hex.EncodeToString(h[:])
		delete(c.missing, name)
		if kind == mMissing {
			c.missing[name] = true
		}
		bytes += int64(len(block))
		if err := c.w.send(kind, h[:], block); err != nil {
			return 0, err
		}
		if kind == mGone {
			break
		}
	}
	if err := c.w.send(mBlocksEnd); err != nil {
		return 0, err
	}
	old := c.w.timeout
	c.w.timeout = max(applyWait, old)
	defer func() { c.w.timeout = old }()
	kind, answer, err := c.w.recv()
	var r reason
	switch {
	case err != nil:
		return 0, err
	case kind == mApplied:
		return bytes, nil
	case kind == mDropped && json.Unmarshal(answer, &r) == nil:
		if r.Text == "" {
			return 0, errDropped
		}
		return 0, &CopyRefused{r.Text}
	}
	return 0, errProtocol
}

// block reads what the follower asks for, or says why there is nothing: the
// round is no longer true, the block is lost here, or nobody has it any more.
func (c *Copy) block(ctx context.Context, h [32]byte, named bool) (byte, []byte, error) {
	name := hex.EncodeToString(h[:])
	known, err := c.s.knows(ctx, name)
	if err != nil {
		return 0, nil, err
	}
	var data []byte
	if known {
		data, err = c.s.large(ctx, name)
		if err == nil {
			return mBlock, data, nil
		}
		if errors.Is(err, errBucket) || ctx.Err() != nil {
			return 0, nil, err
		}
		if known, err = c.s.knows(ctx, name); err != nil {
			return 0, nil, err
		}
	}
	switch {
	case known:
		if !errors.Is(err, fs.ErrNotExist) {
			c.s.log.Warn("a block that cannot be read is left out of the copy", "block", name)
		}
		return mMissing, nil, nil
	case named: // cleaned up since the snapshot
		return mGone, nil, nil
	}
	return mForget, nil, nil
}
