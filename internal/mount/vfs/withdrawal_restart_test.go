package vfs

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

type pausedWithdrawal struct {
	api.Drive
	deliver bool
	stopped atomic.Bool
}

func (d *pausedWithdrawal) Commit(ctx context.Context, q api.CommitRequest) (api.CommitResult, error) {
	if q.WithdrawIf == nil {
		return d.Drive.Commit(ctx, q)
	}
	if d.deliver {
		d.Drive.Commit(ctx, q)
	}
	d.stopped.Store(true)
	<-ctx.Done()
	return api.CommitResult{}, ctx.Err()
}

// A second session still wants one of the files that we asked for separately.
// Losing the withdrawal reply must not decide either request.
func TestRestartAfterSharedCreateWithdrawal(t *testing.T) {
	const drop, keep = "drop.txt", "keep.txt"
	s := newSplitRig(t, drop, keep)
	s.together(drop, keep)
	if left := s.settle(); left != 2 {
		t.Fatalf("got %d pending saves, want two", left)
	}
	before := s.holds()
	var first api.CommitRequest
	s.wire.mu.Lock()
	for _, q := range s.wire.saves {
		if len(q.Ops) == 1 && q.Ops[0].Path == drop {
			first = q
		}
	}
	s.wire.mu.Unlock()
	peer := api.CommitRequest{Key: api.NewKey(), Session: "peer", Ops: first.Ops}
	_, err := s.agent.Commit(bg, peer)
	var held *api.Error
	if !errors.As(err, &held) || held.Code != api.CodeHeld || held.Hold != before[drop] {
		t.Fatalf("second session did not share the request: %v", err)
	}

	s.do(s.fs.Close())
	wire := &pausedWithdrawal{Drive: s.wire, deliver: true}
	s.rig.drive.Drive = wire
	s.open()
	s.do(s.remove(drop))
	s.waitFor("withdrawal reply", wire.stopped.Load)
	s.crash()
	waiting, err := Waiting(s.dir)
	s.do(err)
	if !slices.Equal(waiting, []string{drop, keep}) {
		t.Fatalf("journal after lost withdrawal: %v", waiting)
	}
	s.rig.drive.Drive = s.wire
	s.open()
	s.do(s.save("other", "independent"))
	s.waitFor("unrelated save", func() bool {
		return s.files() == "other" && s.fs.Status().Unsent == 2
	})
	equal(t, "requests after restart", s.holds(), before)
	s.approve(before[keep])
	s.refuse(before[drop])
	s.reopen()
	s.flush()
	want := map[string]string{keep: keep, "other": "independent"}
	equal(t, "here", s.tree(), want)
	equal(t, "drive", s.drive(), want)
	for _, q := range []api.CommitRequest{first, peer} {
		hash, err := q.RequestHash()
		s.do(err)
		_, err = s.agent.Commit(bg, api.CommitRequest{Key: q.Key, AnswerFor: hash[:]})
		if !errors.As(err, &held) || held.Code != api.CodeForbidden || held.Withdrawn != "" {
			t.Fatalf("session %q lost the refusal: %v", q.Session, err)
		}
	}
}

// The owner lifts a rule, then restores it while the replacement's withdrawal
// of the earlier draft is still in the journal.
func TestRuleReturnsDuringEditWithdrawal(t *testing.T) {
	const a, b = "a.txt", "b.txt"
	s := newMixedRig(t, []string{a, b}, "*.txt")
	s.do(s.save(a, "draft"))
	s.waitFor("draft", func() bool { return s.held(a) != "" })
	old := s.held(a)
	s.do(s.save(b, "waiting"))
	s.waitFor("other edit", func() bool { return s.held(b) != "" })
	other := s.held(b)
	rules, err := s.owner.Rules(bg)
	s.do(err)
	lifted, err := s.owner.SetRules(bg, api.Rules{Rev: rules.Rev})
	s.do(err)
	s.do(s.fs.Close())
	wire := &pausedWithdrawal{Drive: s.wire}
	s.rig.drive.Drive = wire
	s.open()
	s.do(s.save(a, "synced"))
	s.waitFor("first withdrawal", wire.stopped.Load)
	equal(t, "before restart", s.drive(), map[string]string{a: "synced", b: b})
	equal(t, "waiting", s.holds(), map[string]string{a: old, b: other})
	s.crash()

	rules.Rev = lifted.Rev
	_, err = s.owner.SetRules(bg, rules)
	s.do(err)
	s.rig.drive.Drive = s.wire
	s.open()
	s.waitFor("news", s.fs.current.Load)
	s.settle()
	equal(t, "after restart", s.holds(), map[string]string{b: other})
	if _, err := apitest.Settle(bg, s.owner, old, true); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("old draft still approvable: %v", err)
	}
	s.do(s.save(a, "fresh"))
	s.settle()
	fresh := s.held(a)
	if fresh == "" || fresh == old || fresh == other {
		t.Fatalf("wrong approval for fresh edit: %q", fresh)
	}
	equal(t, "new requests", s.holds(), map[string]string{a: fresh, b: other})
	equal(t, "local", s.tree(), map[string]string{a: "fresh", b: "waiting"})
	s.approve(fresh)
	s.settle()
	equal(t, "approved", s.drive(), map[string]string{a: "fresh", b: b})
	equal(t, "still pending", s.holds(), map[string]string{b: other})
	s.approve(other)
	s.flush()
	equal(t, "final", s.drive(), map[string]string{a: "fresh", b: "waiting"})
	equal(t, "local", s.tree(), s.drive())
	history, err := s.owner.Changes(bg, 0, 10)
	s.do(err)
	if len(history.Changes) != 5 || history.More {
		t.Errorf("got %d changes, want two originals, replacement and two approvals", len(history.Changes))
	}
}
