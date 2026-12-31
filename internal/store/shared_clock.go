package store

import (
	"fmt"
	"time"
)

// Cleaning up removes what is old, and one computer with a wrong clock must not
// decide that for all. So its time there is at most the newest one that another
// computer wrote into the log, and what has passed here since. A clock can also
// jump, so that grows by no more than oneLook each time that it is asked for.
const (
	othersKey  = "others"
	oneLook    = 24 * time.Hour
	keepOthers = time.Hour
)

// others is the time of another computer, and that of this one when it was heard.
type others struct{ theirs, ours time.Time }

func (o others) text() string { return fmt.Sprintf("%d %d", o.theirs.UnixNano(), o.ours.UnixNano()) }

// loadOthers takes over what an earlier start wrote down.
func (s *Store) loadOthers(text string) {
	var theirs, ours int64
	if _, err := fmt.Sscan(text, &theirs, &ours); err == nil {
		s.sh.mu.Lock()
		defer s.sh.mu.Unlock()
		s.sh.others = others{time.Unix(0, theirs), time.Unix(0, ours)}
	}
}

// heardOthers notes the time in a round or snapshot of another computer.
func (s *Store) heardOthers(theirs time.Time) {
	sh, now := s.sh, s.clock().Round(0)
	sh.mu.Lock()
	sh.others = others{theirs.Round(0), now}
	keep := sh.othersKept.IsZero() || now.Sub(sh.othersKept).Abs() >= keepOthers
	if keep {
		sh.othersKept = now
	}
	sh.mu.Unlock()
	if keep {
		s.keepOthers()
	}
}

func (s *Store) keepOthers() {
	s.sh.mu.Lock()
	o := s.sh.others
	s.sh.mu.Unlock()
	if o.theirs.IsZero() || s.attached {
		return
	}
	if err := s.changeLocal(func(all map[string]string) { all[othersKey] = o.text() }); err != nil {
		s.log.Warn("cannot note the time of the other computers", "error", err)
	}
}

// cleanTime is the time by which old things may go.
func (s *Store) cleanTime() time.Time {
	now := s.now()
	if s.sh == nil {
		return now
	}
	sh, here := s.sh, s.clock().Round(0)
	most := oneLook
	if s.opt.trustClock {
		most = 1 << 62
	}
	sh.mu.Lock()
	o := &sh.others
	if o.theirs.IsZero() { // no other computer ever wrote anything
		sh.mu.Unlock()
		return now
	}
	o.theirs = o.theirs.Add(min(max(here.Sub(o.ours), 0), most))
	o.ours = here
	bound := o.theirs
	sh.mu.Unlock()
	s.keepOthers()
	if bound.Before(now) {
		return bound
	}
	return now
}

// keyTime is the time of an answer that is kept for retries. A clock that is slow
// here must not make another computer forget it sooner.
func (s *Store) keyTime() time.Time {
	now := s.now()
	if s.sh == nil {
		return now
	}
	here := s.clock().Round(0)
	s.sh.mu.Lock()
	defer s.sh.mu.Unlock()
	if o := s.sh.others; !o.theirs.IsZero() {
		if theirs := o.theirs.Add(max(here.Sub(o.ours), 0)); theirs.After(now) {
			return theirs
		}
	}
	return now
}
