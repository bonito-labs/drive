package store

import (
	"context"
	"errors"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// givesWay marks the context of a read for the index. While others download, all
// but one of its downloads stop, and later go on where they were. The one keeps
// the index from waiting for good when somebody always reads.
type givesWay struct{}

var errGaveWay = errors.New("this download gave way to another")

// quietFor is how long nobody else may download before the index has the line to
// itself again. A long file comes as one block after another.
const quietFor = 500 * time.Millisecond

// On a line that carries less than narrowRate bytes a second, several downloads gain
// the index little, and what is on its way delays others. It is asked again
// after narrowFor.
const (
	narrowRate = 500 << 10
	narrowFor  = 30 * time.Second
)

// lane is who downloads now. The mutex of sharedBlocks guards it.
type lane struct {
	others  int       // downloads that somebody waits for
	last    time.Time // when others became 0
	going   *loading  // the one for the index that never stops
	active  int       // requests under way
	narrow  time.Time // until then the line is taken to be narrow
	changed chan struct{}
}

func (v *lane) change() {
	close(v.changed)
	v.changed = make(chan struct{})
}

// enter counts a download that is new, or that somebody now waits for.
func (b *sharedBlocks) enter(l *loading) {
	v := &b.lane
	if l.later {
		return
	}
	v.others++
	if v.going == l {
		v.going = nil
	}
	for _, one := range b.loading {
		if !one.later || one.stop == nil {
			continue
		}
		if v.going == nil {
			v.going = one
		} else if one != v.going {
			one.stop(errGaveWay)
		}
	}
	v.change()
}

func (b *sharedBlocks) leave(l *loading) {
	v := &b.lane
	if !l.later {
		if v.others--; v.others == 0 {
			v.last = time.Now()
		}
	}
	if v.going == l {
		v.going = nil
	}
	v.change()
}

// allowed waits until l may download, and returns the context for that.
func (b *sharedBlocks) allowed(ctx context.Context, l *loading) (context.Context, error) {
	for {
		b.mu.Lock()
		v := &b.lane
		if l.later && v.going == nil {
			v.going = l
		}
		left := max(quietFor-time.Since(v.last), time.Until(v.narrow))
		if !l.later || v.going == l || v.others == 0 && left <= 0 {
			v.active++
			ctx, l.stop = context.WithCancelCause(ctx)
			b.mu.Unlock()
			return ctx, nil
		}
		if v.others > 0 {
			left = time.Hour
		}
		changed := v.changed
		b.mu.Unlock()
		select {
		case <-changed:
		case <-time.After(left):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// ended notes that a request which allowed let begin has ended. If all of a block
// came and others were under way, that tells how much the line carries.
func (b *sharedBlocks) ended(size int, took time.Duration, whole bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	v := &b.lane
	if whole && v.active > 1 && size > api.MaxInline && float64(v.active*size) < narrowRate*took.Seconds() {
		v.narrow = time.Now().Add(narrowFor)
	}
	v.active--
}
