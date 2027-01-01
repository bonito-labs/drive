package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/remote"
	"github.com/bonito-labs/drive/internal/sharedlog"
)

var (
	errAgain = errors.New("another computer was first, so the batch runs again")
	// errPerhaps is errAgain after a snapshot, which may have the change.
	errPerhaps = fmt.Errorf("%w, unless a snapshot has it", errAgain)
	errForeign = errors.New("the round belongs to other data")
	errOffline = errors.New("the shared storage cannot be reached")
	errNewer   = errors.New("a newer version of Bonito changed the shared data")
	errLater   = errors.New("the round was not kept, as others fill the memory")
)

var (
	// trustFor is how long a write goes ahead without asking for newer rounds
	// first. It would find out anyway, but only after all its work.
	trustFor = 10 * time.Second
	// appendFor is how long a small round may take to get into the log. Programs
	// that use a mounted folder wait for it, and give up after a minute.
	appendFor = 15 * time.Second
	// settleFor is how long a write waits to learn whether it was saved, and
	// settleLate how long when the storage was silent before.
	settleFor  = 15 * time.Second
	settleLate = 3 * time.Second
	// openFor is how long opening takes new rounds before it lets people in.
	// The poller gets the rest.
	openFor = 3 * time.Second
	// contendFor is how long a write lets other computers go first.
	contendFor = time.Minute
	// streakFor is how long one computer writes before it lets others in.
	streakFor = 3 * time.Second
	// lastWait is how long closing waits for a round that is on its way.
	lastWait = 2 * time.Second
)

const (
	readAhead  = 8        // rounds
	largeRound = 16 << 20 // after one of these, only the next is read ahead. Not more than this waits in memory

	// Limits for a computer that was away for long, once it has a listing.
	farAhead = 32          // rounds
	farBytes = 2 << 20     // of them together, compressed
	farTime  = time.Second // for the listing, and for the rounds before
)

// offer is a round on its way to the log.
type offer struct {
	round sharedlog.Round
	after []func()
	// reread is for a round that may be in the log with other content.
	reread bool
}

// call is something else that has to happen on the writer.
type call struct {
	fn   func() error
	done chan error
}

func (s *Store) call(ctx context.Context, fn func() error) error {
	c := call{fn, make(chan error, 1)}
	select {
	case s.sh.calls <- c:
		return <-c.done
	case <-ctx.Done():
		return ctx.Err()
	case <-s.closing:
		return closed()
	}
}

func (s *Store) sharedWriter() {
	sh := s.sh
	defer sh.cancel()
	go func() {
		<-s.closing
		wait := lastWait
		if now := s.Shared(); now.Offline || now.Unknown {
			wait = 0
		}
		select {
		case <-time.After(wait):
			sh.cancel()
		case <-sh.ctx.Done():
		}
	}()
	defer func() {
		if err := errors.Join(s.dropWork(), sh.main.close(), sh.look.close()); err != nil {
			s.log.Warn("closing the shared data", "error", err)
		}
	}()
	for {
		sh.step("ready")
		// When both wait, each has its turn.
		select {
		case j := <-s.jobs:
			s.turn(j)
			sh.step("ready")
		default:
		}
		select {
		case c := <-sh.calls:
			c.done <- c.fn()
			continue
		default:
		}
		select {
		case j := <-s.jobs:
			s.turn(j)
		case c := <-sh.calls:
			c.done <- c.fn()
		case <-s.closing:
			for {
				select {
				case j := <-s.jobs:
					s.turn(j)
				default:
					return
				}
			}
		}
	}
}

// alone runs fn while no other process on this computer writes the shared data.
func (s *Store) alone(ctx context.Context, fn func() error) error {
	lock, err := s.waitLock(ctx, sharedLock)
	if err != nil {
		return err
	}
	defer unlock(lock)
	return fn()
}

func (s *Store) waitLock(ctx context.Context, name string) (*os.File, error) {
	for end := time.Now().Add(contendFor); ; time.Sleep(2 * time.Millisecond) {
		lock, err := lockFile(filepath.Join(s.dir, name))
		if !lockBusy(err) {
			return lock, err
		}
		if ctx.Err() != nil || time.Now().After(end) {
			return nil, api.Errorf(api.CodeUnavailable, "Another Bonito program on this computer is saving something. Try again in a moment.")
		}
	}
}

// giveWay pauses now and then while this computer keeps writing. One that lost a
// round has to read it before it can try again, and would never be in time.
func (s *Store) giveWay() {
	sh := s.sh
	wait := min(max(3*sh.took, 300*time.Millisecond), 2*time.Second)
	now := time.Now()
	if sh.streak.IsZero() || now.Sub(sh.ended) > wait {
		sh.streak = now
	} else if now.Sub(sh.streak) > streakFor {
		select {
		case <-time.After(wait):
		case <-s.closing:
		}
		sh.streak = time.Now()
	}
}

// turn is a computer that lost several rounds in a row and asks for the next one.
type turn struct {
	ID     string        `json:"id"`
	Writer string        `json:"writer"`
	Wait   time.Duration `json:"wait"` // at most, in case it never comes
}

const (
	askAfter = 3 // lost rounds
	maxTurn  = 20 * time.Second
)

// letGo waits while it is the turn of another computer.
func (s *Store) letGo(ctx context.Context) error {
	sh := s.sh
	for {
		var text string
		if there, err := sh.look.get(`SELECT value FROM meta WHERE key = ?`, []any{turnKey}, &text); err != nil || !there {
			return err
		}
		var who turn
		all, err := s.readLocal()
		if err != nil || json.Unmarshal([]byte(text), &who) != nil || who.Writer == all[computerKey] {
			return err
		}
		if who.ID != sh.asked {
			sh.asked, sh.until = who.ID, time.Now().Add(min(who.Wait, maxTurn))
		}
		if !time.Now().Before(sh.until) {
			return nil
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-s.closing:
			return nil
		}
		if _, err := s.pull(ctx, nil); err != nil {
			return err
		}
	}
}

// ask writes a round that only asks for the next one. It is small, so it gets
// in where a large one is always too late.
func (s *Store) ask(ctx context.Context, wait time.Duration) error {
	all, err := s.readLocal()
	if err != nil {
		return err
	}
	text, err := json.Marshal(turn{newID("trn"), all[computerKey], wait})
	if err != nil {
		return err
	}
	if err := s.needWork(); err != nil {
		return err
	}
	nonce := s.sh.at.next()
	if err := s.mark(nonce, string(text)); err != nil {
		return errors.Join(err, s.dropWork())
	}
	return s.offerWork(ctx, nonce, nil, nil)
}

// turn runs a job, with those that arrive meanwhile, and answers them.
func (s *Store) turn(first *job) {
	s.turnJobs([]*job{first}, maxBatch)
}

func (s *Store) turnJobs(jobs []*job, limit int) {
	s.giveWay()
	err := s.alone(s.sh.ctx, func() error {
		err := s.rounds(&jobs, time.Now(), limit)
		if s.attached {
			if err := s.dropWork(); err != nil {
				s.log.Warn("the working copy could not be removed", "error", err)
			}
		}
		return err
	})
	s.upgraded()
	if errors.Is(err, sharedlog.ErrTooLarge) && s.sh.old.Load() {
		// Each write changes the tables first.
		err = tooLargeUpdate()
		if len(jobs) == 1 && jobs[0].upgrade {
			s.sh.broken = err
			s.sh.set(func(st *SharedState) { st.Problem = err.Error() })
		}
	} else if errors.Is(err, sharedlog.ErrTooLarge) {
		if len(jobs) > 1 {
			// Requeueing can form the same oversized batch indefinitely.
			for _, j := range jobs {
				// A split starts a new write. Honor the same cancellation
				// signals as a caller waiting to enqueue another attempt.
				select {
				case <-s.closing:
					j.err = closed()
				case <-j.ctx.Done():
					j.err = j.ctx.Err()
				default:
					s.turnJobs([]*job{j}, 1)
					continue
				}
				close(j.done)
			}
			return
		}
		err = api.Errorf(api.CodeInvalid, "This changes too much at once for drives that several computers share. Nothing was changed. Do it in smaller parts.")
	} else if err != nil {
		err = s.fault(err)
	}
	full, fresh := false, true
	for _, j := range jobs {
		if err != nil && !leaves(j.err) {
			j.err = err
		}
		if isDiskFull(j.err) {
			full, fresh = true, fresh && j.tries == 0
		}
	}
	if full {
		s.dropWork() // it takes as much room as the database
		if !fresh {
			full = giveRoom(s.dir)
		}
	}
	for _, j := range jobs {
		j.again = full && isDiskFull(j.err)
		close(j.done)
	}
}

// leaves reports whether a job ended to do something outside of the transaction
// and come back. That holds whatever became of the batch.
func leaves(err error) bool {
	var need *needMerge
	var far needBlocks
	var late behind
	return errors.As(err, &need) || errors.As(err, &far) || errors.As(err, &late)
}

// rounds runs the jobs until what they change is in the log.
func (s *Store) rounds(jobs *[]*job, start time.Time, limit int) error {
	sh := s.sh
	asked, perhaps := false, false
	for {
		if err := s.ready(sh.ctx); err != nil {
			return friendly(unsure(perhaps, err))
		}
		if err := s.needWork(); err != nil {
			return err
		}
		for _, j := range *jobs {
			j.err = nil
		}
		t, err := s.run(jobs, start, limit)
		var pages []sharedlog.Page
		if err == nil {
			pages, err = s.pagesOf(sh.work.changed())
		}
		if err != nil {
			return errors.Join(err, s.dropWork())
		}
		if pages == nil {
			// A refusal may come from something that is no longer so.
			if s.refused(*jobs) && sh.silence() > time.Since(start) {
				if n, err := s.pull(sh.ctx, nil); err != nil {
					return friendly(err)
				} else if n > 0 {
					continue
				}
			}
			for _, fn := range t.after {
				fn()
			}
			return nil
		}
		nonce := sh.at.next()
		if err := s.mark(nonce, ""); err != nil {
			return errors.Join(err, s.dropWork())
		}
		err = s.offerWork(sh.ctx, nonce, pages, t.after)
		if !errors.Is(err, errAgain) {
			return friendly(err)
		}
		perhaps = errors.Is(err, errPerhaps)
		if lost := sh.lost; lost >= askAfter && !asked {
			wait := min(max(4*time.Since(start)/time.Duration(lost), time.Second), maxTurn)
			for range 2 * readAhead {
				if err := s.ask(sh.ctx, wait); err == nil {
					asked = true
					break
				} else if !errors.Is(err, errAgain) {
					return friendly(err)
				}
			}
		}
		if !perhaps && time.Since(start) > contendFor {
			return api.Errorf(api.CodeUnavailable, "Other computers keep saving at the same time, so nothing was saved. Try again in a moment.")
		}
	}
}

// offerWork offers what the working copy has beyond the database. pages is what
// is known of that.
func (s *Store) offerWork(ctx context.Context, nonce string, pages []sharedlog.Page, after []func()) error {
	more, err := s.pagesOf(s.sh.work.changed())
	if err != nil {
		return errors.Join(err, s.dropWork())
	}
	o, err := s.offerOf(nonce, pages, more)
	if err != nil {
		return errors.Join(err, s.dropWork())
	}
	o.after = after
	return s.offer(ctx, o)
}

func (s *Store) refused(jobs []*job) bool {
	for _, j := range jobs {
		if j.err != nil && !leaves(j.err) {
			return true
		}
	}
	return false
}

// unsure keeps an error from saying that nothing was saved when a round that was
// sent before may be in the log.
func unsure(perhaps bool, err error) error {
	if perhaps && errors.Is(err, errOffline) {
		return undecided()
	}
	return err
}

// friendly turns trouble with the storage into what a person can read.
func friendly(err error) error {
	switch {
	case errors.Is(err, sharedlog.ErrDamaged):
		return damagedRound()
	case errors.Is(err, errOffline):
		return unreachable()
	case errors.Is(err, errNewer):
		return needsUpdate()
	}
	return err
}

// ready makes sure that a write starts from the newest state, as far as known.
func (s *Store) ready(ctx context.Context) error {
	sh := s.sh
	switch {
	case sh.log == nil:
		return api.Errorf(api.CodeUnavailable, "This data is shared through a storage, and this command was not told which. Nothing was changed.")
	case sh.broken != nil:
		return sh.broken
	case s.Shared().Newer:
		return needsUpdate()
	}
	if err := s.align(); err != nil {
		return err
	}
	if sh.at.seq == 0 {
		return api.Errorf(api.CodeUnavailable, "The server here has not finished putting its data into the shared storage. Start it, then try again.")
	}
	perhaps := false
	if sh.pending != nil {
		err := s.settle(ctx, settleFor)
		if err != nil && !errors.Is(err, errAgain) {
			return friendly(err)
		}
		perhaps = errors.Is(err, errPerhaps)
	}
	if sh.silence() > trustFor {
		if _, err := s.pull(ctx, nil); err != nil {
			return unsure(perhaps, err)
		}
	}
	return unsure(perhaps, s.letGo(ctx))
}

// align looks at what another process on this computer did to the database.
func (s *Store) align() error {
	sh := s.sh
	at, err := sh.look.place()
	if err != nil || at == sh.at {
		return err
	}
	began := sh.at == place{}
	sh.at = at
	sh.set(func(st *SharedState) { st.Seq = at.seq })
	if began {
		return nil
	}
	sh.before = nil
	s.wakeUp()
	sh.touch()
	return s.dropWork()
}

func (s *Store) needWork() (err error) {
	if s.sh.work == nil {
		s.sh.work, err = s.openWork()
	}
	return err
}

func (s *Store) dropWork() error {
	w := s.sh.work
	if w == nil {
		return nil
	}
	s.sh.work = nil
	return w.close()
}

// run is batch for the working copy: it runs the jobs in one transaction there.
func (s *Store) run(jobs *[]*job, start time.Time, limit int) (*txn, error) {
	q := s.sh.work.q
	t := &txn{conn: q}
	begin := func() error {
		err := q.exec("BEGIN IMMEDIATE")
		if err == nil && s.sh.old.Load() {
			err = upgrade(t)
		}
		return err
	}
	err, begun := begin(), true
	for i := 0; err == nil && i < len(*jobs); i++ {
		if !begun {
			if err = begin(); err != nil {
				break
			}
			begun = true
		}
		if i == 0 {
			if s.try(t, (*jobs)[0]) != nil {
				q.exec("ROLLBACK")
				begun = false
			}
		} else if err = s.step(t, (*jobs)[i]); err != nil {
			break
		}
		if len(*jobs) < limit && time.Since(start) < batchTime {
			s.sh.step("ready")
			select {
			case j := <-s.jobs:
				*jobs = append(*jobs, j)
			default:
			}
		}
	}
	if err == nil && begun {
		err = q.exec("COMMIT")
	}
	if err != nil {
		q.exec("ROLLBACK")
		clear(q.forks)
	}
	return t, err
}

// mark writes which round this is, whose turn is next, and what can wait for a
// round.
func (s *Store) mark(nonce, next string) error {
	q := s.sh.work.q
	if err := q.exec("BEGIN IMMEDIATE"); err != nil {
		return err
	}
	err := q.exec(`UPDATE meta SET value = ? WHERE key = ?`, place{s.sh.at.seq + 1, nonce}.text(), placeKey)
	if err == nil {
		err = q.exec(`DELETE FROM meta WHERE key = ?`, turnKey)
	}
	if err == nil && next != "" {
		err = q.exec(`INSERT INTO meta (key, value) VALUES (?, ?)`, turnKey, next)
	}
	for token, when := range s.used.all() {
		if err == nil {
			err = q.exec(`UPDATE tokens SET last_used = ?1 WHERE id = ?2 AND COALESCE(last_used, 0) < ?1 - ?3`, when.UnixNano(), token, int64(usedEvery))
		}
	}
	if err == nil {
		err = q.exec("COMMIT")
	}
	if err != nil {
		q.exec("ROLLBACK")
	}
	return err
}

// pagesOf reads those of the pages in the working copy that differ from what
// everybody has. It returns nil when none does.
func (s *Store) pagesOf(set pageSet) ([]sharedlog.Page, error) {
	sh := s.sh
	var pages []sharedlog.Page
	err := sh.look.snapshot(func() error {
		old, err := sh.look.shape()
		if err != nil {
			return err
		}
		now, err := sh.work.q.shape()
		if err != nil {
			return err
		}
		if old.pages != now.pages {
			pages = []sharedlog.Page{}
		}
		for pgno := old.pages + 1; pgno <= now.pages; pgno++ {
			set.add(pgno)
		}
		return set.each(now.pages, func(pgno uint32) error {
			if now.empty(pgno) {
				return nil
			}
			data, err := sh.work.q.rawPage(pgno, now.pageSize)
			if err != nil {
				return err
			}
			if pgno <= old.pages {
				if had, err := sh.look.rawPage(pgno, old.pageSize); err != nil || samePage(pgno, had, data) {
					return err
				}
			}
			pages = append(pages, sharedlog.Page{No: pgno, Data: data})
			return nil
		})
	})
	return pages, err
}

// offerOf makes the next round of pages. A later list replaces what an earlier
// one says of a page.
func (s *Store) offerOf(nonce string, lists ...[]sharedlog.Page) (*offer, error) {
	sh := s.sh
	is, err := sh.work.q.shape()
	if err != nil {
		return nil, err
	}
	r := sharedlog.Round{Seq: sh.at.seq + 1, Nonce: nonce, Time: s.clock().UTC(), PageSize: is.pageSize, Pages: is.pages}
	if _, err := sh.work.q.get("PRAGMA user_version", nil, &r.Schema); err != nil {
		return nil, err
	}
	all, err := s.readLocal()
	if err != nil {
		return nil, err
	}
	r.Writer = all[computerKey]
	had := map[uint32]int{}
	for _, list := range lists {
		for _, p := range list {
			if i, ok := had[p.No]; ok {
				r.Changed[i] = p
				continue
			}
			had[p.No] = len(r.Changed)
			r.Changed = append(r.Changed, p)
		}
	}
	return &offer{round: r}, nil
}

func sizeOf(r sharedlog.Round) int64 { return int64(len(r.Changed)) * int64(r.PageSize) }

// sending is how much longer a large round takes on a slow line.
func sending(r sharedlog.Round) time.Duration {
	return time.Duration(sizeOf(r)) * time.Second / (50 << 10)
}

// append returns what the log has.
func (s *Store) append(ctx context.Context, o *offer) (sharedlog.Round, error) {
	ctx, cancel := context.WithTimeout(ctx, appendFor+sending(o.round))
	defer cancel()
	s.sh.mine = o.round.Nonce
	err := s.sh.log.Append(ctx, o.round)
	if err != nil || !o.reread {
		return o.round, err
	}
	r, err := s.sh.log.Read(ctx, o.round.Seq)
	if err != nil {
		err = fmt.Errorf("%w: %w", sharedlog.ErrUnknown, err)
	}
	return r, err
}

// offer writes a round to the log and then into the database. The round is what
// the working copy has beyond it. errAgain means that it is not in the log, and
// that the jobs have to run on something newer.
func (s *Store) offer(ctx context.Context, o *offer) error {
	sh, start := s.sh, time.Now()
	if err := sh.step("committed"); err != nil {
		return err
	}
	r, err := s.append(ctx, o)
	if err == nil {
		sh.hears()
		if err := s.land(r, true); err != nil {
			return errors.Join(err, s.dropWork())
		}
		sh.ended, sh.lost = time.Now(), 0
		sh.took = sh.ended.Sub(start)
		o.done()
		return nil
	}
	if e := sh.step("not-appended"); e != nil {
		return e
	}
	s.undo(o.round)
	switch {
	case errors.Is(err, sharedlog.ErrTaken), errors.Is(err, sharedlog.ErrUnknown), errors.Is(err, remote.ErrUnavailable), errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		// Also a name that is taken can be taken by this very round, when the
		// first answer was lost.
		sh.pending = o
		if errors.Is(err, context.DeadlineExceeded) {
			ctx, cancel := context.WithTimeout(ctx, settleLate+sending(o.round))
			defer cancel()
			return s.settle(ctx, settleLate)
		}
		return s.settle(ctx, settleFor)
	case errors.Is(err, sharedlog.ErrCompacted):
		if err := s.leap(ctx, err); err != nil {
			return err
		}
		s.wakeUp()
		return errAgain
	case errors.Is(err, sharedlog.ErrTooLarge):
		return err
	}
	return s.offline(err)
}

func (o *offer) done() {
	for _, fn := range o.after {
		fn()
	}
}

// offline notes why the storage could not be used.
func (s *Store) offline(err error) error {
	if err == nil || errors.Is(err, errForeign) || errors.Is(err, errNewer) || api.CodeOf(err) == api.CodeFull || s.Shared().Problem != "" {
		return err
	}
	if errors.Is(err, sharedlog.ErrNewer) {
		s.sh.set(func(st *SharedState) { st.Newer = true })
		return errNewer
	}
	was := false
	s.sh.set(func(st *SharedState) { was, st.Offline = st.Offline, true })
	if !was {
		s.log.Warn("the shared storage cannot be used", "error", err)
	}
	return fmt.Errorf("%w: %w", errOffline, err)
}

// undo takes a round out of the working copy again.
func (s *Store) undo(r sharedlog.Round) {
	sh := s.sh
	if sh.work == nil {
		return
	}
	var set pageSet
	for _, p := range r.Changed {
		set.add(p.No)
	}
	clear(sh.work.q.forks)
	err := patchFrom(sh.work.raw, sh.look, set)
	sh.work.changed()
	if err == nil {
		var at place
		if at, err = sh.work.q.place(); err == nil && at == sh.at {
			return
		}
	}
	s.dropWork()
}

// settle finds out whether the pending round is in the log, and writes it when
// nobody else took its place. Nothing else may be written before that is known,
// as the round could still arrive.
func (s *Store) settle(ctx context.Context, most time.Duration) error {
	sh := s.sh
	o := sh.pending
	sh.set(func(st *SharedState) { st.Unknown = true })
	over := func() {
		sh.pending = nil
		sh.set(func(st *SharedState) { st.Unknown = false })
	}
	end := time.Now().Add(most)
	for wait := 20 * time.Millisecond; ; wait = min(2*wait, 2*time.Second) {
		// Whoever keeps losing is probably more than one round behind.
		all := s.fetch(ctx, o.round.Seq, 1<<min(sh.lost, 3))
		r, err := all[0].r, all[0].err
		if errors.Is(err, fs.ErrNotExist) {
			if r, err = s.append(ctx, o); errors.Is(err, sharedlog.ErrTaken) {
				r, err = sh.log.Read(ctx, o.round.Seq)
			}
		}
		if err == nil {
			ours := r.Nonce == o.round.Nonce
			over()
			sh.hears()
			if sh.at.seq < r.Seq { // or another process did it already
				if err := s.take(r); err != nil {
					return err
				}
			}
			if ours {
				sh.lost = 0
				o.done()
				return nil
			}
			sh.lost++
			defer s.wakeUp()
			for _, next := range all[1:] {
				if next.err != nil || next.r.Seq != sh.at.seq+1 {
					break
				}
				if err := s.take(next.r); err != nil {
					return err
				}
			}
			return errAgain
		}
		if errors.Is(err, sharedlog.ErrCompacted) || errors.Is(err, sharedlog.ErrDamaged) {
			// Whether the snapshot has it, the jobs find out by their keys.
			if err := s.leap(ctx, err); errors.Is(err, sharedlog.ErrDamaged) || errors.Is(err, errNewer) {
				return err
			} else if err != nil {
				return undecided()
			}
			over()
			s.wakeUp()
			return errPerhaps
		}
		if errors.Is(err, sharedlog.ErrNewer) {
			return s.offline(err)
		}
		if ctx.Err() != nil || time.Now().Add(wait).After(end) {
			s.offline(err)
			return undecided()
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}
	}
}

// take applies a round that this computer does not have, to both databases.
func (s *Store) take(r sharedlog.Round) error {
	sh := s.sh
	_, before, _ := strings.Cut(r.Nonce, "/")
	switch {
	case r.Schema > s.tables():
		return s.offline(sharedlog.ErrNewer)
	case sh.at.seq == 0 && r.Nonce != sh.at.nonce:
		return errForeign
	case sh.at.seq > 0 && before != sh.at.id() || r.Seq != sh.at.seq+1:
		return s.breaks(fmt.Errorf("round %d does not follow what is here", r.Seq))
	}
	is, err := sh.look.shape()
	if err != nil {
		return err
	}
	if r.PageSize != is.pageSize || r.Pages == 0 || r.Pages > maxPages {
		return s.breaks(fmt.Errorf("round %d describes a database of another shape", r.Seq))
	}
	for _, p := range r.Changed {
		if p.No == 0 || p.No > r.Pages || len(p.Data) != r.PageSize {
			return s.breaks(fmt.Errorf("round %d has a page that cannot be", r.Seq))
		}
	}
	if err := s.remember(); err != nil {
		return err
	}
	if sh.work != nil {
		clear(sh.work.q.forks)
		if err := patchRound(sh.work.raw, r); err != nil {
			s.dropWork()
		} else {
			sh.work.changed()
		}
	}
	if err := s.land(r, false); err != nil {
		return errors.Join(err, s.dropWork())
	}
	if r.Writer == sh.me && r.Nonce != sh.mine && sh.caught {
		// This folder was copied to another computer, or that one from here.
		s.rename()
	}
	if r.Writer != sh.me {
		s.heardOthers(r.Time)
	}
	return nil
}

// breaks ends all writing here: this copy and the log do not fit together.
func (s *Store) breaks(why error) error {
	s.log.Error("this copy does not fit the shared data", "error", why)
	s.sh.broken = api.Errorf(api.CodeUnavailable, "The copy of the shared data on this computer does not fit the storage any more, so it is not used for changes. Put the folder %s aside and connect to the storage again.", s.dir)
	s.sh.set(func(st *SharedState) { st.Problem = s.sh.broken.Error() })
	return s.sh.broken
}

// land writes a round that is in the log into the database that all here read.
func (s *Store) land(r sharedlog.Round, own bool) error {
	sh := s.sh
	if err := sh.step("appended"); err != nil {
		return err
	}
	err := patchRound(sh.main, r)
	for outOfSpace(err) && giveRoom(s.dir) {
		err = patchRound(sh.main, r)
	}
	at, e := sh.look.place()
	switch want := (place{r.Seq, r.Nonce}); {
	case e == nil && at == want:
	case err != nil || e != nil:
		sh.mu.Lock()
		sh.heard = time.Time{} // fetch it again before anything else
		sh.mu.Unlock()
		s.log.Error("a change is in the shared storage but could not be written here", "error", errors.Join(err, e))
		if isBusy(err) {
			return api.Errorf(api.CodeUnavailable, "This was saved in the shared storage, but another program is using the database on this computer. Try again in a moment.")
		}
		return api.Errorf(api.CodeUnavailable, "This was saved in the shared storage, but this computer could not write it to its own disk. Check the disk, then try again.")
	default:
		return s.breaks(fmt.Errorf("round %d left the database at %d", r.Seq, at.seq))
	}
	sh.at = at
	s.written.Store(true)
	sh.latest.Store(r.Time.UnixNano())
	s.count(r, own)
	return sh.step("applied")
}

// pull takes all rounds that are new, and returns how many there were. have is
// the first of them when the caller read it already.
func (s *Store) pull(ctx context.Context, have *sharedlog.Round) (n int, err error) {
	return s.pullFor(ctx, have, 1<<62)
}

// pullFor is pull that begins nothing more after a while.
func (s *Store) pullFor(ctx context.Context, have *sharedlog.Round, most time.Duration) (n int, err error) {
	sh, start := s.sh, time.Now()
	// Let an in-flight poll finish, then keep the request budget for
	// catch-up. The poller releases the slot before calling the writer.
	select {
	case sh.reading <- struct{}{}:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	defer func() {
		<-sh.reading
		if n > 0 {
			s.wakeUp()
		}
	}()
	next := []fetched{}
	if have != nil && have.Seq == sh.at.seq+1 {
		next = append(next, fetched{r: *have})
	}
	var sizes map[int64]int64
	far, narrow := false, false
	var answered int
	var checking <-chan struct{}
	var few, many pace
	for width, limit := 1, readAhead; ; {
		if n > 0 && time.Since(start) > most {
			return n, nil
		}
		if len(next) == 0 {
			if far && sizes[sh.at.seq+1] == 0 {
				var err error
				ctx, cancel := context.WithTimeout(ctx, farTime)
				sizes, err = sharedlog.Sizes(ctx, sh.log.Objects(), sh.at.seq, 1000)
				cancel()
				narrow = err != nil
			}
			if far && !narrow {
				width = max(width, fitting(sizes, sh.at.seq+1))
			}
			checking = sh.snapshotCheck()
			asked := time.Now()
			next = s.fetch(ctx, sh.at.seq+1, width)
			took := time.Since(asked)
			if width > readAhead {
				many.add(width, took)
			} else if width == readAhead {
				few.add(width, took)
			}
			// Storage that refuses some of the requests makes many at once slower.
			narrow = narrow || many.slower(few)
			// More at once is no help on a slow line, and would delay opening.
			far = !narrow && width >= readAhead && took < farTime
			answered = 0
			for _, f := range next {
				if f.err == nil || errors.Is(f.err, fs.ErrNotExist) {
					answered++
				}
			}
			width = min(2*width, limit)
		}
		one := next[0]
		if errors.Is(one.err, errLater) {
			next, width, far = nil, 1, false
			continue
		}
		if sizeOf(one.r) > largeRound {
			width, far = 1, false
		}
		next = next[1:]
		switch {
		case errors.Is(one.err, fs.ErrNotExist):
			sh.hears()
			sh.caught = true
			return n, nil
		case errors.Is(one.err, sharedlog.ErrCompacted), errors.Is(one.err, sharedlog.ErrDamaged):
			if err := s.leap(ctx, one.err); err != nil {
				return n, err
			}
			next, n = nil, n+1
			continue
		case answered > 0 && errors.Is(one.err, remote.ErrUnavailable):
			// Even a small batch can hit a request limit when others are
			// reading. Retry the first missing round with at most as many
			// requests as got answers. Each refusal shrinks the batch, so
			// a round that stays unavailable still takes us offline.
			limit = min(limit, answered)
			next, far, narrow, width = nil, false, true, limit
			continue
		case checking != nil && errors.Is(one.err, remote.ErrUnavailable):
			// A snapshot lookup may have taken the last request. Try the
			// missing round once on its own after that lookup finishes.
			select {
			case <-checking:
			case <-ctx.Done():
				return n, ctx.Err()
			}
			next, width, far = nil, 1, false
			continue
		case one.err != nil:
			return n, s.offline(one.err)
		}
		if err := s.take(one.r); err != nil {
			return n, err
		}
		n++
	}
}

// pace is how long rounds took to come.
type pace struct {
	rounds int
	took   time.Duration
}

func (p *pace) add(rounds int, took time.Duration) { p.rounds, p.took = p.rounds+rounds, p.took+took }

func (p pace) slower(than pace) bool {
	return p.took*time.Duration(than.rounds) > than.took*time.Duration(p.rounds)
}

// fitting is how many of the rounds from one on may be read at once.
func fitting(sizes map[int64]int64, from int64) int {
	sum := int64(0)
	for n := range farAhead {
		size, ok := sizes[from+int64(n)]
		if !ok {
			return n + 1 // to find out in the same turn that there are no more
		}
		if sum += size; sum > farBytes {
			return n
		}
	}
	return farAhead
}

type fetched struct {
	r   sharedlog.Round
	err error
}

// fetch reads several rounds at once, for a computer that was away for long.
func (s *Store) fetch(ctx context.Context, from int64, n int) []fetched {
	all := make([]fetched, n)
	var group sync.WaitGroup
	var ahead atomic.Int64
	others, full := context.WithCancel(ctx)
	defer full()
	for i := range all {
		group.Go(func() {
			its := others
			if i == 0 {
				its = ctx
			}
			r, err := s.sh.log.Read(its, from+int64(i))
			if i > 0 && (ahead.Add(sizeOf(r)) > largeRound || err != nil && others.Err() != nil && ctx.Err() == nil) {
				r, err = sharedlog.Round{}, errLater
				full()
			}
			all[i] = fetched{r, err}
		})
	}
	group.Wait()
	return all
}

// leap gets past a round that is gone or damaged, which why says.
func (s *Store) leap(ctx context.Context, why error) error {
	err := s.jump(ctx)
	if err != nil && errors.Is(why, sharedlog.ErrDamaged) && !errors.Is(err, sharedlog.ErrNewer) && api.CodeOf(err) != api.CodeFull {
		s.log.Warn("no snapshot helps against the damage in the shared storage", "error", err)
		err = why
	}
	return s.offline(err)
}

// jump goes to the newest snapshot, when the rounds up to it cannot be read.
func (s *Store) jump(ctx context.Context) error {
	sh := s.sh
	if sh.at.seq == 0 {
		return errForeign // what is here was never in the log
	}
	name := filepath.Join(s.dir, "joining.tmp")
	defer removeAll(name, name+"-wal", name+"-shm")
	at, err := s.restoreLatest(ctx, name, sh.at.seq)
	if err != nil {
		return err
	}
	if err := errors.Join(s.dropWork(), s.remember()); err != nil {
		return err
	}
	if err := onDatabase(ctx, databaseURL(name), func(from *conn) error {
		return patchFrom(sh.main, from, pageSet{all: true})
	}); err != nil {
		return err
	}
	if now, err := sh.look.place(); err != nil {
		return err
	} else if now != at {
		return s.breaks(errors.New("the snapshot is not what the database has now"))
	}
	sh.at = at
	s.written.Store(true)
	sh.set(func(st *SharedState) { st.Seq = at.seq })
	sh.touch()
	return nil
}
