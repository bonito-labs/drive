package history

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/textedit"
)

// Let the stale request fail normally, then delay both attempts at the new base.
type delayedAppend struct {
	api.Drive
	base int64
	late []api.CommitRequest
}

func (d *delayedAppend) Commit(ctx context.Context, q api.CommitRequest) (api.CommitResult, error) {
	if len(q.Ops) != 1 || q.Ops[0].Base == d.base {
		return d.Drive.Commit(ctx, q)
	}
	d.late = append(d.late, q)
	return api.CommitResult{}, api.Errorf(api.CodeUnavailable, "No reply.")
}

// A complete check is only about the history seen so far. The same empty
// result can precede either a successful append or a stale one.
func TestAppendEvidenceBeforeDelivery(t *testing.T) {
	for _, outcome := range []string{"saved", "stale"} {
		t.Run(outcome, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const path, row = "results.csv", "one,done"
				d := newDrive(t)
				d.write(path, "worker,status\n")
				file := d.entry(path)
				add := func(w api.Actor, line string) {
					t.Helper()
					_, err := textedit.Append(t.Context(), d.as(w), d.entry(path), []byte(line), api.CommitRequest{Session: w.Session}, time.Minute)
					if err != nil {
						t.Fatal(err)
					}
				}
				// Neither a matching session alone nor a matching user alone is enough.
				add(api.Actor{User: bob.User, Session: robot.Session}, row)
				add(api.Actor{User: robot.User, Session: "other"}, row)
				add(api.Actor{User: "u3", Session: "third"}, "three,done")
				wire := &delayedAppend{Drive: d.as(robot), base: file.Rev}
				_, err := textedit.Append(t.Context(), wire, file, []byte(row), api.CommitRequest{Session: robot.Session}, time.Minute)
				var pending *textedit.UnconfirmedError
				if !errors.As(err, &pending) || pending.BaseRev != 4 || len(wire.late) != 2 || wire.late[0].Key != wire.late[1].Key {
					t.Fatalf("expected an unconfirmed retry at revision 4, got %v and %d requests", err, len(wire.late))
				}
				check := func(through int64, matches ...int64) {
					t.Helper()
					got, err := CheckAppend(t.Context(), d, file.ID, file.Rev, robot.User, robot.Session, []byte(row))
					if err != nil || !got.Complete || got.Through != through || !slices.Equal(got.Matches, matches) {
						t.Fatalf("got %+v, %v, want %v through %d", got, err, matches, through)
					}
				}
				check(4)
				if outcome == "stale" {
					add(bob, "five,done")
				}
				for _, q := range wire.late {
					result, err := wire.Drive.Commit(t.Context(), q)
					if outcome == "stale" {
						if api.CodeOf(err) != api.CodeStale {
							t.Fatalf("late commit: %v, want stale", err)
						}
						check(5)
					} else {
						if err != nil || result.Seq != 5 {
							t.Fatalf("late commit: sequence %d, %v", result.Seq, err)
						}
						check(5, 5)
					}
				}
				if outcome == "saved" {
					// A new append of the same row has its own key and adds a second match.
					add(robot, row)
					check(6, 5, 6)
				}
			})
		})
	}
}
