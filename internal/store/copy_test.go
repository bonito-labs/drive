package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

var quick = CopyOptions{Gap: time.Millisecond, Heartbeat: 10 * time.Millisecond}

// cutter breaks a connection after some whole messages or some bytes, counted
// over both directions. A negative count never cuts.
type cutter struct {
	mu            sync.Mutex
	frames, bytes int
	kind          byte // cut before the first message of this kind
	ends          [2]net.Conn
	half          [2]struct {
		head []byte
		rest int
	}
}

type cutEnd struct {
	net.Conn
	c    *cutter
	side int
}

func (e cutEnd) Write(p []byte) (int, error) {
	c := e.c
	c.mu.Lock()
	h := &c.half[e.side]
	n, cut := 0, false
	for n < len(p) && !cut {
		if c.bytes == 0 || c.frames == 0 || len(h.head) == 0 && c.kind != 0 && p[n] == c.kind {
			cut = true
			break
		}
		step := 1
		if len(h.head) < 5 {
			h.head = append(h.head, p[n])
			if len(h.head) == 5 {
				h.rest = int(binary.BigEndian.Uint32(h.head[1:]))
			}
		} else {
			step = min(h.rest, len(p)-n)
			if c.bytes > 0 {
				step = min(step, c.bytes)
			}
			h.rest -= step
		}
		n += step
		if c.bytes > 0 {
			c.bytes -= step
		}
		if len(h.head) == 5 && h.rest == 0 {
			h.head = h.head[:0]
			if c.frames > 0 {
				c.frames--
			}
		}
	}
	c.mu.Unlock()
	written, err := e.Conn.Write(p[:n])
	if cut {
		c.ends[0].Close()
		c.ends[1].Close()
		return written, errors.New("cut")
	}
	return written, err
}

func pipe(c *cutter) (leader, follower net.Conn) {
	a, b := net.Pipe()
	if c == nil {
		return a, b
	}
	c.ends = [2]net.Conn{a, b}
	return cutEnd{a, c, 0}, cutEnd{b, c, 1}
}

func never() *cutter { return &cutter{frames: -1, bytes: -1} }

// link is one connection between a leader and a copy of it.
type link struct {
	t        testing.TB
	copy     *Copy
	cancel   context.CancelFunc
	sent     chan error
	received chan error
}

func connect(t testing.TB, s *Store, r *Replica, c *cutter, opt CopyOptions) *link {
	ctx, cancel := context.WithCancel(bg)
	a, b := pipe(c)
	l := &link{t: t, copy: s.NewCopy(a, opt), cancel: cancel, sent: make(chan error, 1), received: make(chan error, 1)}
	go func() { l.sent <- l.copy.Run(ctx) }()
	go func() { l.received <- r.Receive(ctx, b) }()
	return l
}

func (l *link) stop() (sent, received error) {
	l.cancel()
	return l.wait()
}

func (l *link) wait() (sent, received error) {
	l.t.Helper()
	for range 2 {
		select {
		case sent = <-l.sent:
			l.sent = nil
		case received = <-l.received:
			l.received = nil
		case <-time.After(time.Minute):
			l.t.Error("a copy did not end")
			return sent, received
		}
	}
	return sent, received
}

// rounds waits until n rounds were applied, for as long as the copy runs.
func (l *link) rounds(n int) {
	l.t.Helper()
	until(l.t, fmt.Sprintf("%d rounds", n), func() bool {
		select {
		case err := <-l.sent:
			l.t.Fatalf("the copy ended before %d rounds: %v, %+v", n, err, l.copy.State())
		case err := <-l.received:
			l.t.Fatalf("the follower ended before %d rounds: %v, %+v", n, err, l.copy.State())
		default:
		}
		return l.copy.State().Rounds >= n
	})
}

func until(t testing.TB, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(time.Minute); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never:", what)
		}
	}
}

func replica(t testing.TB, dir string, opt ReplicaOptions) *Replica {
	t.Helper()
	r, err := OpenReplica(dir, opt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

type leader struct {
	t      testing.TB
	s      *Store
	a      *Account
	d      api.Drive
	secret string

	stop  chan struct{}
	done  sync.WaitGroup
	mu    sync.Mutex
	acked map[string]bool // paths whose commit was answered
	next  int
}

func lead(t testing.TB) *leader {
	s := open(t, t.TempDir())
	t.Cleanup(func() { s.Close() })
	made, err := s.Setup(bg, "Ada", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Account(made.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	info, err := a.CreateDrive(bg, "Work")
	if err != nil {
		t.Fatal(err)
	}
	d, err := a.Open(bg, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	l := &leader{t: t, s: s, a: a, d: d, secret: made.Secret, acked: map[string]bool{}}
	save(t, d, "first.txt", 0, &api.Content{Size: 1, Inline: []byte("x")})
	save(t, d, "large.bin", 0, send(t, d, noise(100<<10)))
	l.acked["first.txt"], l.acked["large.bin"] = true, true
	return l
}

// write saves one new file, sometimes a large one, and notes it when answered.
func (l *leader) write() {
	l.mu.Lock()
	l.next++
	n := l.next
	l.mu.Unlock()
	p := fmt.Sprintf("in/%d/%d.txt", n%7, n)
	data := []byte(strings.Repeat(p, 1+n%200))
	if n%17 == 0 {
		data = noise(70<<10 + n%1000)
	}
	content, err := api.Upload(bg, l.d, strings.NewReader(string(data)))
	if err == nil {
		_, err = l.d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: p, Content: content}}})
	}
	switch api.CodeOf(err) {
	case api.CodeUnavailable: // moving or moved
		time.Sleep(time.Millisecond)
	default:
		if err != nil {
			l.t.Error(err)
			return
		}
		l.mu.Lock()
		l.acked[p] = true
		l.mu.Unlock()
	}
}

// busy keeps writers going until quiet is called.
func (l *leader) busy(writers int, pause time.Duration) (quiet func()) {
	stop := make(chan struct{})
	var done sync.WaitGroup
	for range writers {
		done.Go(func() {
			for {
				select {
				case <-stop:
					return
				case <-time.After(pause):
				}
				l.write()
			}
		})
	}
	var once sync.Once
	quiet = func() { once.Do(func() { close(stop); done.Wait() }) }
	l.t.Cleanup(quiet)
	return quiet
}

func (l *leader) counted() int64 {
	v, err := l.s.Setting(bg, "copied")
	if err != nil {
		l.t.Fatal(err)
	}
	n, _ := strconv.ParseInt(v, 10, 64)
	return n
}

// caughtUp waits until the copy has everything, once nothing writes.
func (l *leader) caughtUp(k *link, r *Replica) {
	l.t.Helper()
	until(l.t, "the copy has everything", func() bool {
		return k.copy.State().Rounds > 0 && r.State().Whole && r.State().Count == l.counted()
	})
}

// sidelong copies a replica's files to where they can be opened.
func sidelong(t testing.TB, dir string) string {
	to := t.TempDir()
	if err := copyFile(filepath.Join(dir, replicaFile), filepath.Join(to, databaseFile)); err != nil {
		t.Error(err)
	}
	err := filepath.WalkDir(filepath.Join(dir, "blocks"), func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if e.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o700)
		}
		return os.Link(p, filepath.Join(to, rel))
	})
	if err != nil {
		t.Error(err)
	}
	return to
}

func listing(t testing.TB, d api.Drive, asOf int64) []api.Entry {
	var all []api.Entry
	for opt := (api.ListOptions{Recursive: true, AsOf: asOf}); ; {
		page, err := d.List(bg, opt)
		if err != nil {
			t.Error(err)
			return nil
		}
		all = append(all, page.Entries...)
		if page.Cursor == "" {
			return all
		}
		opt.Cursor = page.Cursor
	}
}

// same checks that the copy is what the leader was at one of its commits.
func (l *leader) same(dir string) {
	t := l.t
	s, err := Attach(sidelong(t, dir), Options{})
	if err != nil {
		t.Error(err)
		return
	}
	defer s.Close()
	checked, err := s.Verify(bg, true)
	if err != nil || len(checked.Problems) != 0 {
		t.Error("the copy is not in order:", checked.Problems, err)
	}
	d, err := (&Account{s: s, token: l.a.token}).Open(bg, "Work")
	if err != nil {
		t.Error(err)
		return
	}
	info, err := d.Info(bg)
	if err != nil {
		t.Error(err)
		return
	}
	got, want := listing(t, d, 0), listing(t, l.d, info.Seq)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("at commit %d the copy has %d entries and the leader had %d, or they differ", info.Seq, len(got), len(want))
	}
}

// dump is a hash of every row of every table.
func dump(t testing.TB, q *conn) map[string]string {
	var tables []string
	if err := q.each(`SELECT name FROM sqlite_schema WHERE type = 'table' ORDER BY name`, nil, func(rows *sql.Rows) (bool, error) {
		var name string
		err := rows.Scan(&name)
		tables = append(tables, name)
		return true, err
	}); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, table := range tables {
		h := sha256.New()
		var lines []string
		if err := q.each(`SELECT * FROM `+table, nil, func(rows *sql.Rows) (bool, error) {
			columns, err := rows.Columns()
			values := make([]any, len(columns))
			for i := range values {
				values[i] = new(any)
			}
			if err == nil {
				err = rows.Scan(values...)
			}
			var line strings.Builder
			for _, v := range values {
				fmt.Fprintf(&line, "%v|", *v.(*any))
			}
			lines = append(lines, line.String())
			return true, err
		}); err != nil {
			t.Fatal(err)
		}
		slices.Sort(lines)
		io.WriteString(h, strings.Join(lines, "\n"))
		out[table] = fmt.Sprintf("%d %x", len(lines), h.Sum(nil)[:8])
	}
	return out
}

// identical compares all of both databases. Nothing may write or receive.
func (l *leader) identical(r *Replica) {
	t := l.t
	t.Helper()
	var here, copied map[string]string
	if err := l.s.read(bg, func(q *conn) error { here = dump(t, q); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := r.reading(bg, func(q *conn) error { copied = dump(t, q); return nil }); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(here, copied) {
		t.Fatalf("the copy differs:\n%v\n%v", here, copied)
	}
}

// settle connects once more and compares everything when the copy is current.
func (l *leader) settle(r *Replica) {
	l.t.Helper()
	k := connect(l.t, l.s, r, nil, quick)
	l.caughtUp(k, r)
	k.stop()
	l.identical(r)
	l.same(r.dir)
}

// attached writes pages that no write of the server itself touches.
func (l *leader) attached() {
	a, err := Attach(l.s.dir, Options{})
	if err != nil {
		l.t.Fatal(err)
	}
	defer a.Close()
	if err := a.SetSetting(bg, "other", strings.Repeat(strconv.Itoa(rand.Int()), 2000)); err != nil {
		l.t.Fatal(err)
	}
}

// shrink makes the database larger and then smaller again.
func (l *leader) shrink() {
	pages := func() (n int64) {
		if err := l.s.db.QueryRowContext(bg, `PRAGMA page_count`).Scan(&n); err != nil {
			l.t.Fatal(err)
		}
		return n
	}
	if err := l.s.SetSetting(bg, "waste", strings.Repeat("x", 4<<20)); err != nil {
		l.t.Fatal(err)
	}
	l.write()
	before := pages()
	if err := l.s.SetSetting(bg, "waste", ""); err != nil {
		l.t.Fatal(err)
	}
	if err := l.s.shrink(bg, true); err != nil {
		l.t.Fatal(err)
	}
	if after := pages(); after > before-800 {
		l.t.Fatalf("the database went from %d to %d pages", before, after)
	}
}

func TestCopyFollowsAServerAtWork(t *testing.T) {
	t.Parallel()
	l := lead(t)
	// A slower comparison must not give the writers more time to grow
	// the next one. Start three concurrent writes for each new round.
	var writers sync.WaitGroup
	t.Cleanup(writers.Wait) // the replica closes first, stopping the hook
	write := func() {
		for range 3 {
			writers.Go(l.write)
		}
	}
	r := replica(t, t.TempDir(), ReplicaOptions{})
	// A comparison reads everything, so a long run makes fewer of them.
	want, every := 12, 1
	if testing.Short() {
		want = 8
	}
	if v, _ := strconv.Atoi(os.Getenv("BONITO_TEST_COPY_ROUNDS")); v > 0 {
		want, every = v, 10
	}
	var rounds int
	r.step = func(name string) error {
		if name == "log-removed" {
			if rounds++; rounds%every == 0 {
				l.same(r.dir)
			}
			write()
		}
		return nil
	}
	write()
	for connection := 0; connection < 3 || rounds < want/2; connection++ {
		k := connect(t, l.s, r, nil, quick)
		for r := 1; r <= min(want, 30)/3; r++ {
			k.rounds(r)
		}
		// Writes of another process, a log that is emptied and started again,
		// and a clean-up go on meanwhile.
		l.attached()
		if _, err := l.s.db.ExecContext(bg, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			t.Fatal(err)
		}
		k.rounds(k.copy.State().Rounds + 3)
		if _, err := l.s.db.ExecContext(bg, `PRAGMA wal_checkpoint(RESTART)`); err != nil {
			t.Fatal(err)
		}
		if _, err := l.s.Clean(bg); err != nil {
			t.Fatal(err)
		}
		l.shrink()
		k.rounds(k.copy.State().Rounds + 3)
		sent, received := k.stop()
		if !errors.Is(sent, context.Canceled) || !errors.Is(received, context.Canceled) {
			t.Fatal(connection, sent, received)
		}
	}
	writers.Wait()
	r.step = func(string) error { return nil }
	l.settle(r)
	if rounds < want/2 {
		t.Fatal("too few rounds:", rounds)
	}
}

func TestCopyWhoseLogStartsAgainBetweenBatches(t *testing.T) {
	t.Parallel()
	l := lead(t)
	r := replica(t, t.TempDir(), ReplicaOptions{})
	k := connect(t, l.s, r, nil, quick)
	l.caughtUp(k, r)
	salt := func() (s [8]byte) {
		f, err := os.Open(filepath.Join(l.s.dir, databaseFile+"-wal"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		f.ReadAt(s[:], 16)
		return s
	}
	restarts := 0
	for i := range 40 {
		l.write()
		was := salt()
		// Once all of the log is in the database, the next write begins it again.
		if _, err := l.s.db.ExecContext(bg, `PRAGMA wal_checkpoint(PASSIVE)`); err != nil {
			t.Fatal(err)
		}
		l.write()
		if salt() != was {
			restarts++
		}
		if i%10 == 9 {
			l.caughtUp(k, r)
		}
	}
	if restarts < 10 {
		t.Fatal("the log did not start again:", restarts)
	}
	l.caughtUp(k, r)
	k.stop()
	l.identical(r)
}

// Giving free room back moves pages without changing a row.
func TestCopyOfPagesThatShrinkingMoved(t *testing.T) {
	t.Parallel()
	l := lead(t)
	r := replica(t, t.TempDir(), ReplicaOptions{})
	k := connect(t, l.s, r, nil, CopyOptions{Gap: time.Millisecond, Heartbeat: time.Hour})
	if err := l.s.SetSetting(bg, "waste", strings.Repeat("x", 4<<20)); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		l.write() // behind the waste, so these move
	}
	if err := l.s.SetSetting(bg, "waste", ""); err != nil {
		t.Fatal(err)
	}
	l.caughtUp(k, r)
	if err := l.s.shrink(bg, true); err != nil {
		t.Fatal(err)
	}
	// The next write may begin the log again, over what is in the database.
	if _, err := l.s.db.ExecContext(bg, `PRAGMA wal_checkpoint(PASSIVE)`); err != nil {
		t.Fatal(err)
	}
	l.write()
	l.caughtUp(k, r)
	k.stop()
	l.identical(r)
}

// What another process writes is not lost with the log that it was in.
func TestCopyOfWhatAnotherProcessWrote(t *testing.T) {
	t.Parallel()
	l := lead(t)
	r := replica(t, t.TempDir(), ReplicaOptions{})
	k := connect(t, l.s, r, nil, CopyOptions{Gap: time.Millisecond, Heartbeat: time.Hour})
	l.caughtUp(k, r)
	for range 5 {
		l.attached()
		if _, err := l.s.db.ExecContext(bg, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
			t.Fatal(err)
		}
		l.write()
		l.caughtUp(k, r)
	}
	k.stop()
	l.identical(r)
}

// A cut at every message, and at random bytes, of the first filling and of a
// later round. The copy stays usable and goes on from where it was.
func TestCopySurvivesCuts(t *testing.T) {
	t.Parallel()
	l := lead(t)
	for range 30 {
		l.write()
	}
	dir := t.TempDir()
	r := replica(t, dir, ReplicaOptions{})
	r.step = func(name string) error {
		if name == "log-removed" {
			l.same(dir)
		}
		return nil
	}
	run := func(c *cutter) (whole bool) {
		t.Helper()
		k := connect(t, l.s, r, c, quick)
		done := func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return c.frames == 0 || c.bytes == 0
		}
		until(t, "a cut or a round", func() bool { return done() || k.copy.State().Rounds >= 2 })
		cut := done()
		k.stop()
		return !cut
	}
	messages := 0
	for n := 1; ; n++ {
		if n%4 == 0 {
			l.write()
		}
		if run(&cutter{frames: n, bytes: -1}) {
			messages = n
			break
		}
		if r.State().Whole {
			l.same(dir)
		}
	}
	t.Log("messages cut:", messages)
	// The same once more for a copy that is whole and behind.
	for n := 1; ; n++ {
		for range 3 {
			l.write()
		}
		done := run(&cutter{frames: n, bytes: -1})
		if !r.State().Whole {
			t.Fatal("a whole copy stays whole")
		}
		l.same(dir)
		if done {
			break
		}
	}
	for range 25 {
		if err := r.Again(); err != nil && rand.IntN(3) == 0 {
			t.Fatal(err)
		}
		run(&cutter{frames: -1, bytes: 1 + rand.IntN(600<<10)})
		l.write()
		run(&cutter{frames: -1, bytes: 1 + rand.IntN(100<<10)})
	}
	l.settle(r)
}

type crash struct{ at string }

// A follower that dies at any step of applying has its old state or the new one
// when it comes back.
func TestCopyCrashWhileApplying(t *testing.T) {
	t.Parallel()
	l := lead(t)
	dir := t.TempDir()
	r := replica(t, dir, ReplicaOptions{})
	l.settle(r)
	for _, step := range []string{"page", "block", "log-written", "log-synced", "grow", "grown", "write", "pages-written", "db-synced", "state-written", "log-removed"} {
		for range 40 { // enough to grow the database and add a large block
			l.write()
		}
		died := make(chan struct{})
		writes := 0
		r.step = func(name string) error {
			if name == "write" {
				writes++
			}
			if name == step && (name != "write" || writes == 3) {
				close(died)
				panic(crash{name})
			}
			return nil
		}
		a, b := pipe(nil)
		ctx, cancel := context.WithCancel(bg)
		sent := make(chan error, 1)
		go func() { sent <- l.s.SendCopy(ctx, a, quick) }()
		func() {
			defer func() {
				if got := recover(); got != (crash{step}) {
					t.Fatal(step, got)
				}
			}()
			r.Receive(bg, b)
		}()
		cancel()
		<-sent
		<-died
		r.Close()
		r = replica(t, dir, ReplicaOptions{})
		// Whole: the old state, or what replaying the log makes of it.
		if err := r.replay(); err != nil {
			t.Fatal(step, err)
		}
		if !r.State().Whole {
			t.Fatal(step, "not whole")
		}
		l.same(dir)
		l.settle(r)
	}
}

func TestCopyWhenTheFollowersDiskIsFull(t *testing.T) {
	t.Parallel()
	l := lead(t)
	dir := t.TempDir()
	r := replica(t, dir, ReplicaOptions{})
	l.settle(r)
	for _, step := range []string{"page", "block", "log-written", "grow"} {
		for range 60 {
			l.write()
		}
		save(t, l.d, step+".bin", 0, send(t, l.d, noise(2<<20)))
		was := r.State()
		r.step = func(name string) error {
			if name == step {
				return &os.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}
			}
			return nil
		}
		k := connect(t, l.s, r, nil, quick)
		sent, received := <-k.sent, <-k.received
		k.cancel()
		var refused *CopyRefused
		if !errors.As(sent, &refused) || !strings.Contains(refused.Reason, "disk space") || received == nil {
			t.Fatal(step, sent, received)
		}
		now := r.State()
		if !now.Whole || now.Count != was.Count || now.Pages != was.Pages || now.Refused == "" {
			t.Fatal(step, was, now)
		}
		if _, err := os.Stat(filepath.Join(dir, applyFile)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(step, "a log was left:", err)
		}
		l.same(dir)
		r.step = func(string) error { return nil }
		l.settle(r)
		if r.State().Refused != "" {
			t.Fatal(r.State().Refused)
		}
	}
}

func TestCopyOfABlockThatGoesOrIsLost(t *testing.T) {
	t.Parallel()
	l := lead(t)
	dir := t.TempDir()
	r := replica(t, dir, ReplicaOptions{})
	l.settle(r)

	// Named in a round and cleaned up before it is asked for.
	data := noise(90 << 10)
	hash := api.HashBlock(data)
	if err := l.d.PutBlock(bg, hash, data); err != nil {
		t.Fatal(err)
	}
	dropped := false
	r.step = func(name string) error {
		if name == "page" && !dropped {
			dropped = true
			if err := l.s.write(bg, func(x *txn) error { return x.exec(`DELETE FROM uploads WHERE hash = ?`, raw(hash)) }); err != nil {
				t.Error(err)
			}
			if gone, err := l.s.dropBlock(bg, hash); !gone || err != nil {
				t.Error(gone, err)
			}
		}
		if name == "log-removed" {
			l.same(dir)
		}
		return nil
	}
	l.settle(r)
	if !dropped {
		t.Fatal("no round")
	}

	// Lost on the leader: the copy goes on without it and knows.
	lost := noise(80 << 10)
	kept := save(t, l.d, "lost.bin", 0, send(t, l.d, lost))
	if err := l.s.blobs.Delete(bg, api.HashBlock(lost)); err != nil {
		t.Fatal(err)
	}
	r.step = func(string) error { return nil }
	k := connect(t, l.s, r, nil, quick)
	l.caughtUp(k, r)
	if r.State().Missing != 1 || k.copy.State().Missing != 1 {
		t.Fatal(r.State().Missing, k.copy.State().Missing)
	}
	// Sent again, it gets there.
	if err := l.s.blobs.Put(bg, api.HashBlock(lost), lost); err != nil {
		t.Fatal(err)
	}
	l.write()
	until(t, "the block", func() bool { return r.State().Missing == 0 })
	k.stop()

	// Taking over without it records that it is lost.
	if err := l.s.blobs.Delete(bg, api.HashBlock(lost)); err != nil {
		t.Fatal(err)
	}
	other := replica(t, t.TempDir(), ReplicaOptions{})
	k = connect(t, l.s, other, nil, quick)
	l.caughtUp(k, other)
	k.stop()
	if err := other.TakeOver(bg, Settings{}); err != nil {
		t.Fatal(err)
	}
	s := open(t, other.dir)
	defer s.Close()
	if isLost, err := s.isLost(bg, api.HashBlock(lost)); !isLost || err != nil {
		t.Fatal(kept.Path, isLost, err)
	}
}

// A restore of a damaged backup leaves out what it cannot read, and someone may
// send that again while another computer already follows.
func TestCopyOfABlockThatIsRepaired(t *testing.T) {
	t.Parallel()
	l := lead(t)
	data := noise(80 << 10)
	kept := save(t, l.d, "kept.bin", 0, send(t, l.d, data))
	save(t, l.d, "later.bin", 0, send(t, l.d, noise(70<<10)))
	backup, restored := t.TempDir(), t.TempDir()
	if _, err := l.s.Backup(bg, backup, false); err != nil {
		t.Fatal(err)
	}
	damaged, err := NewDisk(filepath.Join(backup, "blocks"))
	if err != nil {
		t.Fatal(err)
	}
	if err := damaged.Delete(bg, api.HashBlock(data)); err != nil {
		t.Fatal(err)
	}
	if lost, err := Restore(bg, backup, restored, RestoreOptions{Damaged: true}); err != nil || lost != 1 {
		t.Fatal(lost, err)
	}
	s := open(t, restored)
	defer s.Close()
	l = &leader{t: t, s: s, d: openAs(t, s, l.secret, "Work"), secret: l.secret}

	r := replica(t, t.TempDir(), ReplicaOptions{})
	k := connect(t, l.s, r, nil, quick)
	l.caughtUp(k, r)
	if r.State().Missing != 1 || k.copy.State().Missing != 1 {
		t.Error("nobody is told that a block is missing:", r.State().Missing, k.copy.State().Missing)
	}
	save(t, l.d, "again.bin", 0, send(t, l.d, data))
	reads(t, l.d, kept.ID, 0, data)
	rounds := k.copy.State().Rounds
	k.rounds(rounds + 2)
	l.caughtUp(k, r)
	k.stop()
	if err := r.TakeOver(bg, Settings{}); err != nil {
		t.Fatal(err)
	}
	next := open(t, r.dir)
	defer next.Close()
	reads(t, openAs(t, next, l.secret, "Work"), kept.ID, 0, data)
}

func TestCopyRefusesAnotherServer(t *testing.T) {
	t.Parallel()
	l := lead(t)
	dir := t.TempDir()
	r := replica(t, dir, ReplicaOptions{})
	l.settle(r)
	refused := func(s *Store, want string) {
		t.Helper()
		was := r.State()
		k := connect(t, s, r, nil, quick)
		sent, received := <-k.sent, <-k.received
		k.cancel()
		if received == nil || !strings.Contains(received.Error(), want) {
			t.Fatal(sent, received)
		}
		if now := r.State(); now.Count != was.Count || !now.Whole || !strings.Contains(now.Refused, want) {
			t.Fatal(now)
		}
	}
	other := lead(t)
	refused(other.s, "--again")
	r.change(func(s *followState) { s.Count = 1 << 40 })
	refused(l.s, "older than this copy")
	r.change(func(s *followState) { s.Count = 0 })
	// A leader that is newer than this follower.
	a, b := net.Pipe()
	done := make(chan error, 1)
	go func() { done <- r.Receive(bg, b) }()
	w := newWire(a, time.Minute)
	if err := w.expect(mHello, nil); err != nil {
		t.Fatal(err)
	}
	var said *CopyRefused
	if err := welcome(w, roundHead{Schema: len(migrations) + 1}); !errors.As(err, &said) || !strings.Contains(said.Reason, "newer") {
		t.Fatal(err)
	}
	a.Close()
	<-done
	if err := r.Again(); err != nil {
		t.Fatal(err)
	}
	other.settle(r)
}

// A peer that sends nonsense is refused and changes nothing.
func TestCopyAgainstAHostilePeer(t *testing.T) {
	t.Parallel()
	l := lead(t)
	dir := t.TempDir()
	r := replica(t, dir, ReplicaOptions{})
	l.settle(r)
	was := r.State()
	head := roundHead{Schema: len(migrations), Epoch: was.Epoch, Count: was.Count + 1, PageSize: was.PageSize, Pages: was.Pages}
	pageAt := func(n uint32) []byte {
		return append(binary.BigEndian.AppendUint32(nil, n), make([]byte, was.PageSize)...)
	}
	name := func(size uint32) []byte { return binary.BigEndian.AppendUint32(make([]byte, 32), size) }
	sum := func(parts ...[]byte) []byte { h := sha256.Sum256(slices.Concat(parts...)); return h[:] }
	round := func(w *wire, h roundHead) { w.say(mRound, h) }
	ready := func(w *wire, h roundHead) { w.say(mRound, h); w.expect(mReady, nil) }
	for what, attack := range map[string]func(w *wire, a net.Conn){
		"a huge message":      func(_ *wire, a net.Conn) { a.Write([]byte{mPages, 0xff, 0xff, 0xff, 0xff}) },
		"a large head":        func(w *wire, _ net.Conn) { w.send(mRound, make([]byte, maxSmallJSON+1)); w.flush() },
		"garbage":             func(w *wire, _ net.Conn) { w.send(mRound, []byte("{")); w.flush() },
		"too many pages":      func(w *wire, _ net.Conn) { h := head; h.Pages = maxPages + 1; round(w, h) },
		"a huge database":     func(w *wire, _ net.Conn) { h := head; h.Pages = maxPages; round(w, h); w.recv() },
		"odd page size":       func(w *wire, _ net.Conn) { h := head; h.PageSize = 1000; round(w, h) },
		"filling a whole":     func(w *wire, _ net.Conn) { h := head; h.Fill = true; round(w, h) },
		"page zero":           func(w *wire, _ net.Conn) { ready(w, head); w.send(mPages, pageAt(0)); w.flush() },
		"a page past the end": func(w *wire, _ net.Conn) { ready(w, head); w.send(mPages, pageAt(head.Pages+1)); w.flush() },
		"half a page":         func(w *wire, _ net.Conn) { ready(w, head); w.send(mPages, pageAt(1)[:100]); w.flush() },
		"pages without end": func(w *wire, _ net.Conn) {
			ready(w, head)
			for range head.Pages + 1 {
				if w.send(mPages, pageAt(1)) != nil {
					break
				}
			}
			w.flush()
		},
		"a wrong checksum": func(w *wire, _ net.Conn) { ready(w, head); w.send(mPages, pageAt(1)); w.send(mEnd, sum()); w.flush() },
		"a huge block":     func(w *wire, _ net.Conn) { ready(w, head); w.send(mNames, name(api.BlockSize+1)); w.flush() },
		"half a name":      func(w *wire, _ net.Conn) { ready(w, head); w.send(mNames, name(1)[:35]); w.flush() },
		"another message":  func(w *wire, _ net.Conn) { ready(w, head); w.say(mApplied, struct{}{}) },
		"a block nobody asked": func(w *wire, _ net.Conn) {
			ready(w, head)
			w.send(mEnd, sum())
			w.expect(mNeedEnd, nil)
			w.send(mBlock, make([]byte, 32), []byte("x"))
			w.flush()
		},
		"a block of other content": func(w *wire, _ net.Conn) {
			ready(w, head)
			w.send(mNames, name(70000))
			w.send(mEnd, sum(name(70000)))
			w.recv()
			w.recv()
			w.send(mBlock, make([]byte, 32), make([]byte, 70000))
			w.send(mBlocksEnd)
			w.flush()
		},
		"no blocks": func(w *wire, _ net.Conn) {
			ready(w, head)
			w.send(mNames, name(70000))
			w.send(mEnd, sum(name(70000)))
			w.recv()
			w.recv()
			w.send(mBlocksEnd)
			w.flush()
		},
		"an order to lead": func(w *wire, _ net.Conn) { w.say(mLead, leadOrder{"mov_x"}); w.recv() },
	} {
		a, b := net.Pipe()
		done := make(chan error, 1)
		go func() { done <- r.Receive(bg, b) }()
		w := newWire(a, time.Minute)
		if err := w.expect(mHello, nil); err != nil {
			t.Fatal(what, err)
		}
		if err := welcome(w, head); err != nil {
			t.Fatal(what, err)
		}
		attack(w, a)
		go io.Copy(io.Discard, a)
		select {
		case err := <-done:
			if err == nil {
				t.Fatal(what, "was taken")
			}
		case <-time.After(100 * time.Millisecond):
			a.Close()
			<-done
		}
		a.Close()
		if now := r.State(); now.Count != was.Count || !now.Whole || now.Pages != was.Pages || now.Epoch != was.Epoch || now.TakingOver {
			t.Fatal(what, now)
		}
		// Only the refusal of another kind of server is kept.
		r.change(func(s *followState) { s.Refused = "" })
		l.identical(r)
	}

	// And a follower that sends nonsense to the leader.
	hashes := make([]byte, 32*perFrame)
	for what, attack := range map[string]func(w *wire, a net.Conn){
		"a huge message":   func(_ *wire, a net.Conn) { a.Write([]byte{mHello, 0xff, 0xff, 0xff, 0xff}) },
		"garbage":          func(w *wire, _ net.Conn) { w.send(mHello, []byte("[")); w.flush() },
		"another protocol": func(w *wire, _ net.Conn) { w.say(mHello, hello{Proto: 9}); w.recv() },
		"hashes without end": func(w *wire, _ net.Conn) {
			w.say(mHello, hello{Proto: copyProtocol})
			w.recv()
			w.say(mReady, struct{}{})
			w.recv()
			for range maxPages/16/perFrame + 2 {
				if w.send(mHashes, hashes) != nil {
					break
				}
			}
			w.flush()
		},
		"odd hashes": func(w *wire, _ net.Conn) {
			w.say(mHello, hello{Proto: copyProtocol})
			w.recv()
			w.say(mReady, struct{}{})
			w.recv()
			w.send(mHashes, hashes[:31])
			w.flush()
		},
	} {
		a, b := net.Pipe()
		done := make(chan error, 1)
		go func() { done <- l.s.SendCopy(bg, b, quick) }()
		attack(newWire(a, time.Minute), a)
		go io.Copy(io.Discard, a)
		select {
		case err := <-done:
			if err == nil {
				t.Fatal(what, "was taken")
			}
		case <-time.After(5 * time.Second):
			t.Error(what, "still waits")
			a.Close()
			<-done
		}
		a.Close()
	}
	l.write()
}

func TestCopyPingsKeepAWaitingSideThere(t *testing.T) {
	t.Parallel()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	from, to := newWire(a, time.Minute), newWire(b, time.Minute)
	said := make(chan struct{})
	go func() {
		defer close(said)
		from.ping()
		from.ping() // too soon for another
		from.say(mReady, struct{}{})
	}()
	if err := to.expect(mReady, nil); err != nil {
		t.Fatal(err)
	}
	<-said
	go func() {
		from.send(mPing, []byte("x"))
		from.flush()
	}()
	if _, _, err := to.recv(); !errors.Is(err, errProtocol) {
		t.Fatal(err)
	}
}

// fakeBucket is enough of S3 for what a server does with its blocks.
func fakeBucket(t testing.TB) Options {
	var mu sync.Mutex
	held := map[string][]byte{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		data, ok := held[r.URL.Path]
		switch {
		case r.URL.Query().Has("list-type"):
			io.WriteString(w, "<ListBucketResult></ListBucketResult>")
		case r.Method == http.MethodPut:
			held[r.URL.Path], _ = io.ReadAll(r.Body)
		case r.Method == http.MethodDelete:
			delete(held, r.URL.Path)
		case !ok:
			w.WriteHeader(http.StatusNotFound)
		default:
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
		}
	}))
	t.Cleanup(server.Close)
	return Options{Bucket: "s3://t?endpoint=" + server.URL, Getenv: func(string) string { return "k" }}
}

func TestCopyIntoABucket(t *testing.T) {
	t.Parallel()
	l := lead(t)
	opt := fakeBucket(t)
	dir := t.TempDir()
	r := replica(t, dir, ReplicaOptions{Options: opt})
	large := noise(200 << 10)
	kept := save(t, l.d, "kept.bin", 0, send(t, l.d, large))
	k := connect(t, l.s, r, nil, quick)
	l.caughtUp(k, r)
	k.stop()
	l.identical(r)
	r.Close()
	// The bucket is remembered without being named again.
	r = replica(t, dir, ReplicaOptions{Options: Options{Getenv: opt.Getenv}})
	if err := r.TakeOver(bg, Settings{}); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir, Options{Getenv: opt.Getenv})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, err := s.Account(l.secret, "")
	if err != nil {
		t.Fatal(err)
	}
	d, err := a.Open(bg, "Work")
	if err != nil {
		t.Fatal(err)
	}
	reads(t, d, kept.ID, 0, large)
	if checked, err := s.Verify(bg, true); err != nil || len(checked.Problems) != 0 {
		t.Fatal(checked.Problems, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "blocks")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("blocks on the disk too:", err)
	}
}

// checkLed opens what took over and checks that it works.
func checkLed(t testing.TB, dir, secret string, acked map[string]bool) (*Store, api.Drive) {
	t.Helper()
	s := open(t, dir)
	t.Cleanup(func() { s.Close() })
	a, err := s.Account(secret, "")
	if err != nil {
		t.Fatal(err)
	}
	d, err := a.Open(bg, "Work")
	if err != nil {
		t.Fatal(err)
	}
	has := map[string]bool{}
	for _, e := range listing(t, d, 0) {
		has[e.Path] = true
	}
	for p := range acked {
		if !has[p] {
			t.Fatal("an answered commit is lost:", p)
		}
	}
	checked, err := s.Verify(bg, true)
	if err != nil || len(checked.Problems) != 0 {
		t.Fatal(checked.Problems, err)
	}
	return s, d
}

func TestTakeOverAfterAnyCrash(t *testing.T) {
	t.Parallel()
	l := lead(t)
	draft, err := l.a.CreateDraft(bg, "Work", api.DraftRequest{Name: "idea"})
	if err != nil {
		t.Fatal(err)
	}
	drafted, err := l.a.Open(bg, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	save(t, drafted, "idea.txt", 0, &api.Content{Size: 1, Inline: []byte("i")})
	behind, err := l.a.CreateDraft(bg, "Work", api.DraftRequest{Name: "old"})
	if err != nil {
		t.Fatal(err)
	}
	save(t, l.d, "after-the-drafts.txt", 0, &api.Content{Size: 1, Inline: []byte("y")})
	l.acked["after-the-drafts.txt"] = true
	people, err := l.s.People(bg)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := l.s.Issue(bg, people[0].ID, api.TokenRequest{Label: "bot", Kind: api.AgentToken})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.s.SetSetting(bg, "share", "there"); err != nil {
		t.Fatal(err)
	}
	seq, _ := l.d.Info(bg)
	copied := t.TempDir()
	r := replica(t, copied, ReplicaOptions{})
	l.settle(r)
	r.Close()

	for _, step := range []string{"take-recorded", "changed", "committed", "checkpointed", "renamed", ""} {
		dir := t.TempDir()
		if err := os.CopyFS(dir, os.DirFS(copied)); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(dir, Options{}); !errors.As(err, new(*FollowerError)) {
			t.Fatal(err)
		}
		r := replica(t, dir, ReplicaOptions{})
		place := Settings{Share: "here", EndAgentTokens: true}
		if step != "" {
			r.step = func(name string) error {
				if name == step {
					panic(crash{name})
				}
				return nil
			}
			func() {
				defer func() {
					if got := recover(); got != (crash{step}) {
						t.Fatal(step, got)
					}
				}()
				r.TakeOver(bg, place)
			}()
			r.Close()
			if _, err := Open(dir, Options{}); !errors.As(err, new(*FollowerError)) {
				t.Fatal(step, "a folder that is taking over was opened:", err)
			}
			r = replica(t, dir, ReplicaOptions{})
			if !r.State().TakingOver {
				t.Fatal(step)
			}
			// From now on it takes no rounds.
			a, b := net.Pipe()
			go io.Copy(io.Discard, a)
			if err := r.Receive(bg, b); err == nil {
				t.Fatal(step, "took a round")
			}
		}
		if err := r.TakeOver(bg, place); err != nil {
			t.Fatal(step, err)
		}
		s, d := checkLed(t, dir, l.secret, l.acked)
		info, err := d.Info(bg)
		if err != nil || info.Seq != seq.Seq+seqJump {
			t.Fatal(step, "seq", info.Seq, seq.Seq, err)
		}
		if s.epoch == l.s.epoch {
			t.Fatal("same epoch")
		}
		if share, _ := s.Setting(bg, "share"); share != "here" {
			t.Fatal(share)
		}
		if _, err := s.Account(agent.Secret, ""); err == nil {
			t.Fatal("an agent's token still works")
		}
		next := save(t, d, "new.txt", 0, &api.Content{Size: 1, Inline: []byte("n")})
		if next.Rev != info.Seq+1 || next.Rev >= 1<<53 {
			t.Fatal(next.Rev)
		}
		page, err := d.Changes(bg, 0, 1000)
		if err != nil || page.Next != next.Rev || len(page.Changes) == 0 {
			t.Fatal(page.Next, err)
		}
		history, err := d.History(bg, api.HistoryOptions{Limit: 2})
		if err != nil || history.Changes[0].Seq != next.Rev || history.Changes[1].Seq != seq.Seq {
			t.Fatal(history.Changes, err)
		}
		if old := listing(t, d, seq.Seq+5); len(old) != len(listing(t, d, seq.Seq)) {
			t.Fatal("a time in the gap")
		}
		account, err := s.Account(l.secret, "")
		if err != nil {
			t.Fatal(err)
		}
		on, err := account.Open(bg, draft.ID)
		if err != nil {
			t.Fatal(err)
		}
		save(t, on, "more.txt", 0, &api.Content{Size: 1, Inline: []byte("m")})
		if _, err := account.Open(bg, behind.ID); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{draft.ID, behind.ID} {
			if _, err := account.UpdateDraft(bg, id); err != nil {
				t.Fatal(step, "update", err)
			}
		}
		if checked, err := s.Verify(bg, true); err != nil || len(checked.Problems) != 0 {
			t.Fatal(checked.Problems, err)
		}
		s.Close()
		if _, err := os.Stat(filepath.Join(dir, followFile)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

func TestCopyRestoreAndBackupKeepApart(t *testing.T) {
	t.Parallel()
	l := lead(t)
	r := replica(t, t.TempDir(), ReplicaOptions{})
	l.settle(r)
	if _, err := l.s.Backup(bg, r.dir, false); err == nil {
		t.Fatal("a backup went into a copy")
	}
	if _, err := OpenReplica(l.s.dir, ReplicaOptions{}); err == nil {
		t.Fatal("a server's folder became a copy")
	}
	if _, err := Attach(r.dir, Options{}); err == nil {
		t.Fatal("a copy was attached to")
	}
}

// moveTarget is a server that has nothing yet, turned into a copy.
func moveTarget(t testing.TB) string {
	dir := t.TempDir()
	s := open(t, dir)
	if _, err := s.Setup(bg, "New", "box"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	return dir
}

var there1 = MovedTo{URL: "https://new.example", Fingerprint: "ab"}

// moved checks the end of a move: the old folder never leads, the new one has
// everything that was answered, with the same epoch and numbers.
func (l *leader) moved(dir string) {
	t := l.t
	t.Helper()
	to, err := l.s.Moved(bg)
	if err != nil || to == nil || *to != there1 {
		t.Fatal(to, err)
	}
	seq, err := l.d.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: "late"}}}); !errors.As(err, new(*MovedError)) || api.CodeOf(err) != api.CodeUnavailable {
		t.Fatal(err)
	}
	old := l.s.dir
	epoch := l.s.epoch
	l.s.Close()
	for _, open := range []func(string, Options) (*Store, error){Open, Attach} {
		if _, err := open(old, Options{}); !errors.As(err, new(*MovedError)) {
			t.Fatal(err)
		}
	}
	if _, err := Restore(bg, old, t.TempDir(), RestoreOptions{}); !errors.As(err, new(*MovedError)) {
		t.Fatal("restored from a server that moved:", err)
	}
	s, d := checkLed(t, dir, l.secret, l.acked)
	info, err := d.Info(bg)
	if err != nil || info.Seq != seq.Seq || s.epoch != epoch {
		t.Fatal(info.Seq, seq.Seq, s.epoch, epoch, err)
	}
	save(t, d, "on-the-new.txt", 0, &api.Content{Size: 1, Inline: []byte("n")})
}

func TestMoveUnderLoad(t *testing.T) {
	t.Parallel()
	l := lead(t)
	dir := moveTarget(t)
	r := replica(t, dir, ReplicaOptions{Replace: true, Place: Settings{Share: "here"}})
	quiet := l.busy(3, time.Millisecond)
	move := quick
	move.Move = true
	k := connect(t, l.s, r, nil, move)
	if err := l.s.HandOver(bg, k.copy, there1); err != nil {
		t.Fatal(err)
	}
	sent, received := k.wait()
	if sent != nil && !errors.As(sent, new(*MovedError)) || !errors.Is(received, ErrLeads) {
		t.Fatal(sent, received)
	}
	quiet()
	l.moved(dir)
}

// Cut the move at every message, and try again until it is done. There is never
// a second leader, and there always is a way on.
func TestMoveWithCuts(t *testing.T) {
	t.Parallel()
	seen := map[string]int{}
	kinds := []byte{mLead, mLeading, mEnd, mApplied}
	every := 1
	if testing.Short() {
		every = 3
	}
	for i, n := 0, 1; ; i++ {
		c := &cutter{frames: -1, bytes: -1}
		if i < len(kinds) {
			c.kind = kinds[i]
		} else {
			c.frames = n
			n += every
		}
		l := lead(t)
		for range 5 {
			l.write()
		}
		dir := moveTarget(t)
		r := replica(t, dir, ReplicaOptions{Replace: true})
		move := quick
		move.Move = true
		move.Heartbeat = time.Hour // so that the messages are the same each time
		k := connect(t, l.s, r, c, move)
		err := l.s.HandOver(bg, k.copy, there1)
		_, received := k.stop()
		if err == nil {
			if i < len(kinds) && c.kind != mEnd && c.kind != mApplied {
				t.Fatal("not cut at", c.kind)
			}
			if !errors.Is(received, ErrLeads) {
				t.Fatal(i, received)
			}
			l.moved(dir)
			if i < len(kinds) {
				continue
			}
			t.Log("cuts:", i, seen)
			if seen["answer lost"] == 0 || seen["moved, not told"] == 0 || seen["did not move"] == 0 {
				t.Fatal("a case was not tried:", seen)
			}
			return
		}
		moved, e := l.s.Moved(bg)
		if e != nil {
			t.Fatal(e)
		}
		led := errors.Is(received, ErrLeads)
		switch {
		case led && moved == nil:
			t.Fatal(i, "two leaders")
		case led:
			seen["answer lost"]++
		case moved != nil:
			seen["moved, not told"]++
		default:
			seen["did not move"]++
			// People go on here at once, and the target does not lead.
			l.write()
			if len(l.acked) == 0 {
				t.Fatal("cannot write")
			}
			if _, err := Open(dir, Options{}); !errors.As(err, new(*FollowerError)) {
				t.Fatal(i, err)
			}
		}
		// Again, over a new connection.
		a, b := pipe(nil)
		again := l.s.NewCopy(a, move)
		ran := make(chan error, 1)
		go func() { ran <- again.Run(bg) }()
		got := make(chan error, 1)
		if led {
			s := open(t, dir)
			go func() { got <- s.ConfirmLead(bg, b) }()
			if err := l.s.HandOver(bg, again, there1); err != nil {
				t.Fatal(i, err)
			}
			if err := <-got; err != nil {
				t.Fatal(i, err)
			}
			<-ran
			s.Close()
		} else {
			go func() { got <- r.Receive(bg, b) }()
			if err := l.s.HandOver(bg, again, there1); err != nil {
				t.Fatal(i, err)
			}
			<-ran
			if err := <-got; !errors.Is(err, ErrLeads) {
				t.Fatal(i, err)
			}
		}
		l.moved(dir)
		if t.Failed() {
			return
		}
	}
}

// Both servers die around the record that the old one has moved.
func TestMoveAfterRestarts(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"log-synced", "take-recorded", "changed", "renamed"} {
		l := lead(t)
		dir := moveTarget(t)
		r := replica(t, dir, ReplicaOptions{Replace: true})
		var mu sync.Mutex
		armed := step != "log-synced"
		r.step = func(name string) error {
			mu.Lock()
			defer mu.Unlock()
			if name == step && armed {
				panic(crash{name})
			}
			return nil
		}
		move := quick
		move.Move = true
		a, b := pipe(nil)
		c := l.s.NewCopy(a, move)
		ran, died := make(chan error, 1), make(chan any, 1)
		go func() { ran <- c.Run(bg) }()
		go func(first *Replica, conn net.Conn) {
			defer func() {
				died <- recover()
				conn.Close()
			}()
			first.Receive(bg, conn)
		}(r, b)
		if step == "log-synced" { // the last round, while frozen
			until(t, "a round", func() bool { return c.State().Rounds > 0 })
			mu.Lock()
			armed = true
			mu.Unlock()
		}
		err := l.s.HandOver(bg, c, there1)
		if got := <-died; got != (crash{step}) || err == nil {
			t.Fatal(step, got, err)
		}
		<-ran
		r.Close()
		moved, _ := l.s.Moved(bg)
		old := l.s.dir
		l.s.Close()
		r = replica(t, dir, ReplicaOptions{Replace: true})
		a, b = pipe(nil)
		got := make(chan error, 1)
		if moved == nil {
			// The old one goes on, and can move later.
			l.s = open(t, old)
			defer l.s.Close()
			again := l.s.NewCopy(a, move)
			go func() { ran <- again.Run(bg) }()
			go func() { got <- r.Receive(bg, b) }()
			if err := l.s.HandOver(bg, again, there1); err != nil {
				t.Fatal(step, err)
			}
			<-ran
			if err := <-got; !errors.Is(err, ErrLeads) {
				t.Fatal(step, err)
			}
			continue
		}
		go func() { got <- r.Receive(bg, b) }()
		if err := FinishMove(bg, old, a); err != nil {
			t.Fatal(step, err)
		}
		if err := <-got; !errors.Is(err, ErrLeads) {
			t.Fatal(step, err)
		}
		checkLed(t, dir, l.secret, l.acked)
	}
}

func TestFrozenByAMoveThatDidNotFinish(t *testing.T) {
	t.Parallel()
	l := lead(t)
	c := &clock{at: time.Now()}
	l.s.now = c.now
	freeze := func() {
		t.Helper()
		if err := l.s.write(bg, func(x *txn) error {
			return x.exec(`INSERT INTO meta (key, value) VALUES ('freeze', ?)`,
				fmt.Appendf(nil, `{"url":"https://x","id":"mov_1","until":%q}`, c.now().Add(freezeLife).UTC().Format(time.RFC3339Nano)))
		}); err != nil {
			t.Fatal(err)
		}
	}
	other, err := Attach(l.s.dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	freeze()
	for _, s := range []*Store{l.s, other} {
		if err := s.SetSetting(bg, "x", "y"); api.CodeOf(err) != api.CodeUnavailable {
			t.Fatal(err)
		}
	}
	if _, err := Attach(l.s.dir, Options{}); !errors.As(err, new(*UnfinishedMoveError)) {
		t.Fatal(err)
	}
	c.add(freezeLife + time.Second)
	if err := l.s.SetSetting(bg, "x", "y"); err != nil {
		t.Fatal("a freeze has an end:", err)
	}
	freeze()
	other.Close()
	l.s.Close()
	if _, err := Open(l.s.dir, Options{}); !errors.As(err, new(*UnfinishedMoveError)) {
		t.Fatal(err)
	}
	if err := UndoMove(bg, l.s.dir); err != nil {
		t.Fatal(err)
	}
	if err := UndoMove(bg, l.s.dir); err == nil {
		t.Fatal("nothing to undo")
	}
	open(t, l.s.dir).Close()
}

func TestCloseEndsCopies(t *testing.T) {
	t.Parallel()
	l := lead(t)
	r := replica(t, t.TempDir(), ReplicaOptions{})
	k := connect(t, l.s, r, nil, quick)
	l.caughtUp(k, r)
	l.s.Close()
	k.wait()
	if err := l.s.SendCopy(bg, nopConn{}, quick); err == nil {
		t.Fatal("a closed store copies")
	}
}

type nopConn struct{ io.ReadWriteCloser }

func (nopConn) Close() error { return nil }

// BenchmarkCopy fills a copy of a database of BONITO_BENCH_COPY_MB megabytes
// and reports how fast, and then how fast it finds that nothing differs.
func BenchmarkCopy(b *testing.B) {
	mb, _ := strconv.Atoi(os.Getenv("BONITO_BENCH_COPY_MB"))
	if mb == 0 {
		b.Skip("set BONITO_BENCH_COPY_MB")
	}
	l := lead(b)
	for i := range mb {
		if err := l.s.write(bg, func(x *txn) error {
			return x.exec(`INSERT INTO meta (key, value) VALUES (?, ?)`, fmt.Sprint("fill", i), noise(1<<20))
		}); err != nil {
			b.Fatal(err)
		}
	}
	for b.Loop() {
		r := replica(b, b.TempDir(), ReplicaOptions{})
		for _, what := range []string{"fill-MB/s", "compare-MB/s"} {
			start := time.Now()
			k := connect(b, l.s, r, nil, quick)
			until(b, "a round", func() bool { return k.copy.State().Rounds > 0 })
			b.ReportMetric(float64(mb)/time.Since(start).Seconds(), what)
			k.stop()
		}
		r.Close()
		os.RemoveAll(r.dir)
	}
}
