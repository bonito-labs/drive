package sharedlog

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"time"

	"github.com/bonito-labs/drive/internal/remote"
)

// Compact deletes in two steps: what it finds too old now goes in a call at
// least wait later, by the same Log. So it should run every hour or so while
// the program does.
//
// It keeps the two newest snapshots that are complete, and the oldest one above
// the floor, which becomes the next floor when it is as old as keep. Rounds go
// only while two complete snapshots have them. How old a snapshot is depends on
// the clocks of the computers, but a wrong one can at worst make rounds go early:
// a computer that was away then begins from a snapshot. Nothing forks, see
// log.go.
//
// So keep is no matter of safety. It is how long a computer can be away and get
// only what changed, and find out by itself whether a change it sent before that
// arrived. After a week the whole database is mostly less to load than the rounds.
func (l *Log) Compact(ctx context.Context) error {
	l.compacting.Lock()
	defer l.compacting.Unlock()
	begun := l.now()
	floors, err := l.look(ctx)
	if err != nil {
		return err
	}
	// The chunks come before the snapshots to find those that nobody needs, see
	// snapshot.go, and after them to find out which snapshots are complete.
	before, err := l.chunks(ctx)
	if err != nil {
		return err
	}
	all, err := l.snapshots(ctx)
	if err != nil {
		return err
	}
	after, err := l.chunks(ctx)
	if err != nil {
		return err
	}
	var good []listed
	readable := true
	for _, s := range all {
		switch {
		case errors.Is(s.err, fs.ErrNotExist):
			// Another computer is replacing it. The next call sees how it ends.
			return nil
		case errors.Is(s.err, ErrNewer):
			return s.err
		case s.err != nil:
			readable = false
		case !s.draft && s.complete(after):
			good = append(good, s)
		}
	}

	// Storage that is full takes no floor. The rest can go all the same, and the
	// snapshot that the floor is about, to make room for it.
	var floorErr error
	next := l.nextFloor(good, begun)
	if len(good) > 1 && good[len(good)-2].Seq >= l.owed {
		next = max(next, l.owed)
	}
	if next > l.lowest() {
		if err := l.objects.Create(ctx, numbered(floorDir, next), []byte(l.id)); err != nil && !errors.Is(err, remote.ErrExists) {
			floorErr = err
			if errors.Is(err, remote.ErrFull) {
				l.owed = next
			}
		} else {
			l.mu.Lock()
			l.floor = max(l.floor, next)
			l.mu.Unlock()
			floors = append(floors, next)
		}
	}

	// ripe reports whether name could have gone since long before this call.
	waiting := map[string]time.Time{}
	ripe := func(name string) bool {
		since, ok := l.waiting[name]
		if !ok {
			since = l.now()
		}
		waiting[name] = since
		least, _ := passed(since, begun)
		return ok && least >= wait
	}
	var dead []string

	low, looked := int64(0), false
	for _, n := range floors {
		if ripe(numbered(floorDir, n)) {
			low = max(low, n)
		}
	}
	if low > 0 && (len(good) < 2 || good[len(good)-2].Seq < low) {
		l.log.Warn("old changes stay in the shared storage, as there are not two good snapshots that have them")
		low = 0
	}
	if low > 0 {
		for _, n := range floors {
			if n < low {
				dead = append(dead, numbered(floorDir, n))
			}
		}
		old := []string{logDir, partsDir}
		// Only a create that came late can have made one since. A storage may
		// send the names of 1000 rounds to say that there is none.
		if _, age := passed(l.clearedAt, begun); low <= l.cleared && age < 24*time.Hour {
			old = nil
		}
		looked = old != nil
		for _, dir := range old {
			last := low
			if dir == partsDir {
				last -= reach
			}
			if err := l.list(ctx, dir, "", func(name string) error {
				if n, ok := numberIn(name, dir); ok && n <= last {
					dead = append(dead, name)
				} else if ok {
					return errStop
				}
				return nil
			}); err != nil && !errors.Is(err, errStop) {
				return err
			}
		}
	}

	wanted, err := l.damages(ctx)
	if err != nil {
		return err
	}
	for _, n := range wanted {
		if len(good) > 0 && n <= good[len(good)-1].Seq {
			dead = append(dead, numbered(wantedDir, n))
		}
	}

	floor := max(l.lowest(), l.owed)
	aging := slices.IndexFunc(good, func(s listed) bool {
		// One from a clock that was ahead would not become old for a long time.
		return s.Seq > floor && !s.Time.After(good[len(good)-1].Time)
	})
	kept := map[string]bool{}
	for i, s := range good {
		kept[s.name] = i == aging || i >= len(good)-2
	}
	needed := map[chunk]bool{}
	for _, s := range all {
		for _, c := range s.chunks {
			needed[c] = true
		}
		if !kept[s.name] && ripe(s.name) {
			dead = append(dead, s.name)
		}
	}
	for _, dir := range remote.Scratch {
		if err := l.objects.List(ctx, dir, "", func(o remote.Object) error {
			if ripe(o.Name) {
				dead = append(dead, o.Name)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	l.waiting = waiting
	if readable {
		for c, fine := range before {
			if needed[c] {
				continue
			}
			dead = append(dead, c.name())
			if !fine {
				dead = append(dead, c.name()+badEnd)
			}
		}
	}

	if len(dead) > 0 {
		l.log.Info("removing old data from the shared storage", "objects", len(dead), "rounds up to", low)
	}
	if err := each(ctx, len(dead), func(ctx context.Context, i int) error {
		return l.objects.Delete(ctx, dead[i])
	}); err != nil {
		return errors.Join(floorErr, err)
	}
	if looked {
		l.cleared, l.clearedAt = low, begun
	}
	return floorErr
}

// nextFloor returns the newest round that a snapshot has had for as long as
// rounds are kept, and that two good snapshots have. Both the clock here and the
// time of the newest snapshot must say so, so a computer whose clock is ahead
// does nothing as long as others take the snapshots.
func (l *Log) nextFloor(good []listed, now time.Time) int64 {
	if len(good) < 2 {
		return 0
	}
	next, newest := int64(0), good[len(good)-1].Time
	for _, s := range good[:len(good)-1] {
		if now.Sub(s.Time) >= l.keep && newest.Sub(s.Time) >= l.keep {
			next = s.Seq
		}
	}
	return next
}
