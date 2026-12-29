package history

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// The drive has visible saves at 1 and 3. The intervening page has only
// changes outside this folder. Keep the same filters across all three pages.
type filteredHistory struct {
	api.Drive
}

func (d filteredHistory) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	switch opt.Before {
	case 0:
		opt.Limit = 1
	case 3:
		return api.ChangePage{More: true, Next: 2}, nil
	}
	return d.Drive.History(ctx, opt)
}

func TestUndoThroughEmptyHistoryPage(t *testing.T) {
	d := newDrive(t)
	d.as(robot).write("first", "one")
	d.as(bob).write("elsewhere", "leave alone")
	d.as(robot).write("third", "three")
	pages := filteredHistory{d}
	since := time.Unix(0, 0)
	s := Selection{Session: robot.Session, Since: &since}
	var review string
	got, err := Undo(t.Context(), pages, s, Options{DryRun: true, Review: &review})
	if err != nil || !slices.Equal(got.Seqs, []int64{1, 3}) || len(got.Done) != 2 {
		t.Fatalf("preview: %+v, %v", got, err)
	}
	s.Seqs = got.Seqs
	if _, err := Undo(t.Context(), pages, s, Options{Review: &got.Review}); err != nil {
		t.Fatal(err)
	}
	d.want("elsewhere \"leave alone\"\n")
}

func TestHistoryLookupsThroughEmptyPages(t *testing.T) {
	d := newDrive(t)
	d.as(robot).write("a", "one")
	d.as(bob).write("elsewhere", "two")
	a := d.entry("a")
	for _, stuck := range []bool{false, true} {
		pages := &blankHistory{Drive: d, stuck: stuck}
		user, label, err := Person(t.Context(), pages, robot.Label, nil)
		if pages.pages != 2 || !stuck && (err != nil || user != robot.User || label != robot.Label) || stuck && err == nil {
			t.Errorf("stuck=%t: got %s %s after %d pages, %v", stuck, user, label, pages.pages, err)
		}
	}
	d.as(robot).write("a", "three")
	pages := filteredHistory{d}
	diff, err := DiffLast(t.Context(), pages, a.ID)
	if err != nil || diff.From == nil || diff.From.Rev != 1 || diff.To == nil || diff.To.Rev != 3 {
		t.Errorf("diff: %+v, %v", diff, err)
	}
	changes, err := changesOf(t.Context(), pages, a.ID, 2)
	if err != nil || len(changes) != 2 || changes[1].Seq != 1 {
		t.Errorf("entry: %+v, %v", changes, err)
	}
}

type correctedClock struct{ api.Drive }

func (d correctedClock) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	opt.Limit = 1
	page, err := d.Drive.History(ctx, opt)
	for i, c := range page.Changes {
		page.Changes[i].Time = time.Unix(30-10*c.Seq, 0)
	}
	return page, err
}

func TestUndoSinceClockCorrection(t *testing.T) {
	d := newDrive(t).as(robot)
	d.write("first", "committed at 20")
	d.write("second", "committed at 10")
	since := time.Unix(15, 0)
	s := Selection{Session: robot.Session, Since: &since}
	got, err := Undo(t.Context(), correctedClock{d}, s, Options{DryRun: true})
	if err != nil || !slices.Equal(got.Seqs, []int64{1}) {
		t.Fatalf("preview after a clock correction: %+v, %v", got, err)
	}
}
