package textedit

import (
	"context"
	"math/rand/v2"
	"time"
)

const (
	firstPause   = 4 * time.Millisecond
	longestPause = 250 * time.Millisecond
)

// Wait pauses before another try at a write that someone else got in ahead of.
// The pause is random, so that writers spread out, and grows with try, from 0.
// After a tenth of patience it is short again: whoever waited so long would
// otherwise lose every time against those who just came.
// It says false, at once, when patience since start is used up or ctx is done.
func Wait(ctx context.Context, start time.Time, try int, patience time.Duration) bool {
	longest := min(firstPause<<min(try, 10), longestPause)
	if time.Since(start) > patience/10 {
		longest = firstPause
	}
	pause := rand.N(longest) + time.Millisecond
	if time.Since(start)+pause > patience || ctx.Err() != nil {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(pause):
		return true
	}
}
