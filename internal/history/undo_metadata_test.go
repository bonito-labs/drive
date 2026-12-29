package history

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

type delayedUndoReads struct {
	api.Drive
	calls atomic.Int32
}

func (d *delayedUndoReads) CommitAt(ctx context.Context, seq int64) (api.Commit, error) {
	d.calls.Add(1)
	time.Sleep(time.Second) // one round trip on the virtual clock
	return d.Drive.CommitAt(ctx, seq)
}

func TestUndoMetadataReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDrive(t)
		d.write("a.md", "base")
		a := d.as(robot)
		for range 12 {
			seq := a.write("a.md", "attempt")
			result, err := Undo(t.Context(), a, Selection{Seqs: []int64{seq}}, Options{Session: robot.Session})
			if err != nil || len(result.Commits) != 1 {
				t.Fatal(result, err)
			}
		}
		last := a.write("a.md", "final")
		preview := func(s Selection) (int32, time.Duration) {
			t.Helper()
			slow := &delayedUndoReads{Drive: d}
			start := time.Now()
			plan, err := Undo(t.Context(), slow, s, Options{DryRun: true})
			if err != nil || len(plan.Done) != 1 || plan.Done[0].Action != Reverted {
				t.Fatal(plan, err)
			}
			return slow.calls.Load(), time.Since(start)
		}
		if calls, _ := preview(Selection{Seqs: []int64{last}}); calls != 0 {
			t.Errorf("read %d undos older than the selection", calls)
		}
		// Read each undo once, without waiting for twelve sequential replies.
		if calls, elapsed := preview(Selection{Session: robot.Session}); calls != 12 || elapsed > 2*time.Second {
			t.Errorf("got %d reads in %v of virtual time", calls, elapsed)
		}
	})
}

type outOfOrderReads struct {
	api.Drive
	first int64
	fail  bool
}

func (d outOfOrderReads) CommitAt(ctx context.Context, seq int64) (api.Commit, error) {
	if seq == d.first {
		time.Sleep(time.Second)
		if d.fail {
			return api.Commit{}, api.Errorf(api.CodeUnavailable, "lookup failed")
		}
	}
	return d.Drive.CommitAt(ctx, seq)
}

func TestUndoUsesCommitOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDrive(t)
		s := Selection{Seqs: []int64{d.write("file.md", "keep")}}
		first := d.undo(s)
		d.as(bob).undo(Selection{Seqs: first.Commits})
		for _, fail := range []bool{false, true} {
			drive := outOfOrderReads{d, first.Commits[0], fail}
			r, err := Undo(t.Context(), drive, s, Options{Once: true})
			want := api.CodeStale
			if fail {
				want = api.CodeUnavailable
			}
			if api.CodeOf(err) != want || len(r.Commits) != 0 {
				t.Fatal(r, err)
			}
			d.want("file.md \"keep\"\n")
		}
	})
}
