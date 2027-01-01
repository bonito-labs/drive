package store

import (
	"context"
	"database/sql"
	"errors"
	"hash/fnv"
	"io/fs"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/remote"
	"github.com/bonito-labs/drive/internal/sharedlog"
)

var (
	pollEvery = 2 * time.Second // while something happens
	pollIdle  = 30 * time.Second
	activeFor = 2 * time.Minute // after the last change, or the last look of somebody at the files
	leapEvery = time.Minute     // when a round is damaged

	snapRounds int64 = 500
	snapBytes  int64 = 16 << 20
	snapAge          = 7 * 24 * time.Hour
	snapRetry        = 10 * time.Minute

	compactEvery = time.Hour

	// anyTime picks a time below most, so that not all computers do a thing at once.
	anyTime = func(most time.Duration) time.Duration { return rand.N(most) }
)

// touch notes that somebody looks at the files. Programs that only wait for news,
// as a mounted drive does all day, do not call it.
func (s *Store) touch() {
	if s.sh != nil {
		s.sh.touch()
	}
}

// touch makes the poller ask often for a while, and at once if it pauses.
func (sh *shared) touch() {
	sh.active.Store(wall().UnixNano())
	if sh.asleep.Load() {
		select {
		case sh.nudge <- struct{}{}:
		default:
		}
	}
}

func (sh *shared) busy() bool {
	quiet := wall().UnixNano() - sh.active.Load()
	return quiet >= 0 && quiet < int64(activeFor)
}

// Refresh takes what other computers changed, without waiting for the next look.
func (s *Store) Refresh(ctx context.Context) error {
	if s.sh == nil || s.sh.log == nil {
		return nil
	}
	s.touch()
	return friendly(s.call(ctx, func() error { return s.catchUp(nil) }))
}

// catchUp runs on the writer.
func (s *Store) catchUp(have *sharedlog.Round) error {
	sh := s.sh
	if sh.broken != nil {
		return sh.broken
	}
	return s.alone(sh.ctx, func() error {
		if err := s.align(); err != nil {
			return err
		}
		if sh.pending != nil {
			if err := s.settle(sh.ctx, settleFor); err != nil && !errors.Is(err, errAgain) {
				return err
			}
			have = nil
		}
		if have != nil && have.Seq <= sh.at.seq {
			return nil // it was written here meanwhile
		}
		_, err := s.pull(sh.ctx, have)
		s.upgraded()
		return err
	})
}

// poller looks for rounds of other computers.
func (s *Store) poller() {
	sh := s.sh
	ctx, cancel := context.WithCancel(sh.ctx)
	defer cancel()
	go func() {
		select {
		case <-s.closing:
			cancel()
		case <-ctx.Done():
		}
	}()
	sh.touch()
	wait := pollEvery
	var leapt, full time.Time
	for {
		sh.asleep.Store(true) // first, so that no touch gets lost
		if sh.busy() || s.Shared().Unknown {
			sh.asleep.Store(false)
			wait = pollEvery
		} else {
			wait = min(2*wait, pollIdle)
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-sh.nudge:
		case <-s.closing:
			timer.Stop()
			return
		}
		timer.Stop()
		sh.asleep.Store(false)
		sh.step("woken")
		now := s.Shared()
		if now.Newer || now.Problem != "" {
			continue
		}
		asked := wall()
		var have *sharedlog.Round
		if !now.Unknown {
			// A second read of the same round can take the last request
			// the storage allows while the writer is already catching up.
			select {
			case sh.reading <- struct{}{}:
			default:
				continue
			}
			checking := sh.snapshotCheck()
			r, err := sh.log.Read(ctx, now.Seq+1)
			<-sh.reading
			switch {
			case ctx.Err() != nil:
				continue
			case checking != nil && errors.Is(err, remote.ErrUnavailable):
				continue // the snapshot lookup may have taken the last request
			case errors.Is(err, fs.ErrNotExist):
				sh.hears()
				s.upgradeLate(ctx)
				continue
			case err == nil:
				have = &r
			case errors.Is(err, sharedlog.ErrDamaged) && time.Since(leapt) > leapEvery:
				leapt = time.Now()
			case !errors.Is(err, sharedlog.ErrCompacted):
				s.offline(err)
				continue
			case time.Since(full) < leapEvery:
				continue
			}
		}
		if err := s.call(ctx, func() error { return s.catchUp(have) }); err != nil && ctx.Err() == nil && !now.Offline {
			s.log.Warn("the changes of other computers did not arrive", "error", err, "after", wall().Sub(asked))
			if api.CodeOf(err) == api.CodeFull {
				full = time.Now()
			}
		} else if err == nil {
			s.upgradeLate(ctx)
		}
	}
}

// upgradeLate does what openShared could not do while the storage was away.
func (s *Store) upgradeLate(ctx context.Context) {
	if !s.Shared().Upgrade {
		return
	}
	if err := s.queue(ctx, job{run: upgrade, upgrade: true}); err != nil && ctx.Err() == nil {
		s.log.Warn("the shared data could not be changed for this version of Bonito yet", "error", err)
	}
}

// seen is what people here may be waiting for, as of the last look.
type seen struct {
	seqs   map[int64]int64
	holds  map[int64]uint64
	access uint64
}

func (s *Store) see(now *seen) error {
	q := s.sh.look
	*now = seen{seqs: map[int64]int64{}, holds: map[int64]uint64{}}
	return q.snapshot(func() error {
		if err := q.each(`SELECT n, seq FROM drives`, nil, func(rows *sql.Rows) (bool, error) {
			var n, seq int64
			err := rows.Scan(&n, &seq)
			now.seqs[n] = seq
			return true, err
		}); err != nil {
			return err
		}
		if err := q.each(`SELECT drive, id || ' ' || commits || ' ' || files || ' ' || closed FROM holds
			UNION ALL SELECT parent, CAST(creator AS TEXT) FROM drafts WHERE CAST(creator AS TEXT) ->> '$.asked' IS NOT NULL`, nil, func(rows *sql.Rows) (bool, error) {
			var drive int64
			var what string
			err := rows.Scan(&drive, &what)
			now.holds[drive] += digest(what) // in any order
			return true, err
		}); err != nil {
			return err
		}
		return q.each(`SELECT 't' || id || ' ' || COALESCE(expires, '') FROM tokens UNION ALL SELECT 'g' || token || ' ' || drive || ' ' || folder || ' ' || write || ' ' || path FROM grants
			UNION ALL SELECT 'm' || drive || ' ' || user || ' ' || role FROM members UNION ALL SELECT 'd' || n || ' ' || COALESCE(deleted, '') || ' ' || name FROM drives
			UNION ALL SELECT 'u' || id || ' ' || name || ' ' || admin FROM users`, nil, func(rows *sql.Rows) (bool, error) {
			var what string
			err := rows.Scan(&what)
			now.access += digest(what)
			return true, err
		})
	})
}

// usedEvery is how exact the last use of a token is in shared data. It only goes
// along with a round that there is for another reason.
const usedEvery = time.Hour

func (u *lastUsed) all() map[string]time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	return maps.Clone(u.at)
}

func digest(text string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(text))
	return h.Sum64()
}

// remember looks at the state before the first change from elsewhere.
func (s *Store) remember() error {
	if s.sh.before != nil || s.sh.old.Load() {
		return nil
	}
	var now seen
	if err := s.see(&now); err != nil {
		return err
	}
	s.sh.before = &now
	return nil
}

// wakeUp tells everybody here what came from elsewhere, as the hooks of a
// commit do for one that was made here. Without a state from before, it
// tells them that anything may have changed.
func (s *Store) wakeUp() {
	if s.sh.old.Load() {
		return // upgraded tells them
	}
	old, now := s.sh.before, seen{}
	s.sh.before = nil
	if err := s.see(&now); err != nil {
		s.log.Error("cannot tell who waits what changed", "error", err)
		return
	}
	if old == nil {
		for drive, seq := range now.seqs {
			s.made.drop(drive)
			s.hub.moved(drive, seq)
		}
		s.hub.accessChanged()
		return
	}
	for drive, seq := range now.seqs {
		if was := old.seqs[drive]; was != seq {
			if s.movedFolders(drive, was) {
				s.made.drop(drive)
			}
			s.hub.moved(drive, seq)
		}
		if old.holds[drive] != now.holds[drive] {
			s.hub.held(drive)
		}
	}
	if now.access != old.access {
		s.hub.accessChanged()
	}
}

// movedFolders reports whether someone moved a folder or brought one back. New
// files in it count again when they are deleted, as touchMade has it.
func (s *Store) movedFolders(drive, after int64) bool {
	var one int
	found, err := s.sh.look.get(`SELECT 1 FROM changes WHERE drive = ? AND seq > ? AND kind = ? AND prev <> 0 AND deleted = 0 LIMIT 1`, []any{drive, after, api.Folder}, &one)
	return found || err != nil
}

func (m *madeFiles) drop(drive int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	maps.DeleteFunc(m.files, func(id madeID, _ madeFile) bool { return id.drive == drive })
}

// count keeps track of what a new computer would have to replay.
func (s *Store) count(r sharedlog.Round, own bool) {
	sh := s.sh
	sh.touch()
	sh.mu.Lock()
	sh.state.Seq = r.Seq
	sh.bytes += sizeOf(r)
	due := own && sh.tooLong(r)
	sh.mu.Unlock()
	if due {
		select {
		case sh.due <- struct{}{}:
		default:
		}
	}
}

// tooLong says whether it is time for a snapshot. A large database gets one less
// often, as each is all of it. Only whoever writes makes them, so a computer
// that nobody uses sends nothing.
func (sh *shared) tooLong(r sharedlog.Round) bool {
	size := int64(r.Pages) * int64(r.PageSize)
	rounds := r.Seq - sh.snap.Seq
	return time.Now().After(sh.retry) && (rounds >= snapRounds+size/(50<<10) || sh.bytes >= max(snapBytes, size/2) ||
		rounds > 0 && !sh.snap.Time.IsZero() && r.Time.Sub(sh.snap.Time) > snapAge)
}

// snapshotter saves the database now and then. Two computers may do it at the
// same time, which only costs the second one its work.
func (s *Store) snapshotter() {
	sh := s.sh
	ctx, cancel := context.WithCancel(sh.ctx)
	defer cancel()
	go func() {
		select {
		case <-s.closing:
			cancel()
		case <-ctx.Done():
		}
	}()
	for start := true; ; start = false {
		if !start {
			select {
			case <-sh.due:
			case <-s.closing:
				return
			}
			select {
			case <-time.After(anyTime(2 * pollEvery)):
			case <-s.closing:
				return
			}
		}
		sh.step("saving")
		if err := s.snapshotIfDue(ctx, start); err != nil && ctx.Err() == nil {
			s.log.Warn("a snapshot of the shared data could not be saved", "error", err)
			sh.mu.Lock()
			sh.retry = time.Now().Add(snapRetry)
			sh.mu.Unlock()
		}
	}
}

// snapshotCheck returns the lookup that can compete with the next read.
// With reading held, no new lookup can start.
func (sh *shared) snapshotCheck() <-chan struct{} {
	select {
	case <-sh.checking:
		return nil
	default:
		return sh.checking
	}
}

// snapshotIfDue with needed only makes sure that there is one that others can use.
func (s *Store) snapshotIfDue(ctx context.Context, needed bool) error {
	sh := s.sh
	sh.saving.Lock()
	defer sh.saving.Unlock()
	if s.Shared().Problem != "" {
		return nil // what is here may not be what the others have
	}
	// Don't start a lookup in the middle of a pull. Let a new pull run
	// alongside us unless the bucket refuses its requests.
	select {
	case sh.reading <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	done := make(chan struct{})
	sh.checking = done
	<-sh.reading
	last, err := sh.log.Latest(ctx)
	close(done) // before using the database, since the writer may be waiting
	none := errors.Is(err, fs.ErrNotExist) || errors.Is(err, sharedlog.ErrDamaged)
	if err != nil && !none {
		return err
	}
	var is shape
	if err := s.read(ctx, func(q *conn) (err error) { is, err = q.shape(); return err }); err != nil {
		return err
	}
	sh.mu.Lock()
	if last.Seq > sh.snap.Seq {
		sh.snap, sh.bytes = last, 0
	}
	due := none || last.Wanted > last.Seq && sh.state.Seq >= last.Wanted || !needed && sh.tooLong(sharedlog.Round{Seq: sh.state.Seq, PageSize: is.pageSize, Pages: is.pages, Time: s.clock()})
	sh.mu.Unlock()
	if !due {
		return nil
	}
	return s.snapshot(ctx)
}

// snapshot runs with saving held.
func (s *Store) snapshot(ctx context.Context) error {
	sh := s.sh
	if err := s.room(); err != nil {
		return err
	}
	name := filepath.Join(s.dir, "snapshot.tmp")
	defer removeAll(name)
	snap, err := s.dump(ctx, name)
	if err != nil {
		return err
	}
	// Each new computer would begin with the damage.
	url, _, _ := strings.Cut(databaseURL(name), "?")
	if err := onDatabase(ctx, url+"?immutable=1", (*conn).sound); err != nil {
		return err
	}
	if err := sh.step("dumped"); err != nil {
		return err
	}
	if s.Shared().Problem != "" {
		return nil // the writer found a mismatch while we made the snapshot
	}
	if err := sh.log.Save(ctx, snap, name); err != nil {
		return err
	}
	sh.mu.Lock()
	if snap.Seq > sh.snap.Seq {
		sh.snap, sh.bytes = snap, 0
	}
	sh.mu.Unlock()
	return nil
}

// compactor removes what the snapshots replace. The log deletes in a later call
// what it found in an earlier one, so it has to be called often.
func (s *Store) compactor() {
	sh := s.sh
	ctx, cancel := context.WithCancel(sh.ctx)
	defer cancel()
	go func() {
		select {
		case <-s.closing:
			cancel()
		case <-ctx.Done():
		}
	}()
	for wait := compactEvery/10 + anyTime(compactEvery/2); ; wait = compactEvery {
		select {
		case <-time.After(wait):
		case <-s.closing:
			return
		}
		if s.Shared().Newer {
			continue
		}
		// Not only when saving works, as this makes room in full storage.
		if err := sh.log.Compact(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("old changes in the shared storage could not be removed", "error", err)
		}
		if err := s.snapshotIfDue(ctx, true); err != nil && ctx.Err() == nil {
			s.log.Warn("other computers need a snapshot of the shared data, which could not be saved", "error", err)
		}
	}
}
