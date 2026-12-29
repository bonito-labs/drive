package vfs

import (
	"errors"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// Two sessions ask for the same move. One changes its mind and moves the
// file elsewhere. A late yes skips the stale move and ends both requests.
func TestSharedMoveStaleAnswerAfterRestart(t *testing.T) {
	for _, backend := range []string{"memory", "HTTP"} {
		t.Run(backend, func(t *testing.T) { checkSharedMoveStaleAnswer(t, backend) })
	}
}

func checkSharedMoveStaleAnswer(t *testing.T, backend string) {
	owner, agent, other := heldEditDrive(t, backend)
	answers := &lookups{Drive: agent}
	wire := &splitWire{Drive: answers}
	s := &splitRig{owner: owner, agent: agent, wire: wire}
	s.rig = &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{Drive: wire}}
	_, err := owner.SetRules(bg, api.Rules{Rules: []api.Rule{{
		ID: "own", What: []api.Act{api.ActCreate}, Where: []string{"review.txt"}, Effect: api.RuleHold,
	}}})
	s.do(err)
	made, err := owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{
		Kind: api.OpPut, Path: "notes.txt", Content: &api.Content{Size: 4, Inline: []byte("seed")},
	}}})
	s.do(err)
	s.open()
	t.Cleanup(func() { s.fs.Close() })
	s.waitRead("notes.txt", "seed")
	s.do(s.move("notes.txt", "review.txt"))
	if left := s.settle(); left != 1 {
		t.Fatalf("pending move: %d unsent", left)
	}
	id := s.held("review.txt")
	wire.mu.Lock()
	requests := append([]api.CommitRequest(nil), wire.saves...)
	wire.mu.Unlock()
	if id == "" || len(requests) != 1 || len(requests[0].Ops) != 1 {
		t.Fatalf("hold %q, %d requests", id, len(requests))
	}
	first := requests[0]
	second := api.CommitRequest{Key: api.NewKey(), Session: "other", Ops: first.Ops}
	if _, err := other.Commit(bg, second); second.Key == first.Key || api.CodeOf(err) != api.CodeHeld {
		t.Fatalf("second request: %v", err)
	}

	s.do(s.move("review.txt", "notes.txt"))
	if left := s.settle(); left != 1 {
		t.Fatalf("expected the shared request to remain, left %d", left)
	}
	s.do(s.move("notes.txt", "final.txt"))
	if left := s.settle(); left != 1 {
		t.Fatalf("after rename: %d unsent", left)
	}
	equal(t, "remaining hold", s.holds(), map[string]string{"review.txt": id})
	checkAnswers := func(want api.Code) {
		t.Helper()
		for _, w := range []struct {
			drive api.Drive
			req   api.CommitRequest
		}{{agent, first}, {other, second}} {
			hash, err := w.req.RequestHash()
			s.do(err)
			_, err = w.drive.Commit(bg, api.CommitRequest{Key: w.req.Key, AnswerFor: hash[:]})
			var reply *api.Error
			if !errors.As(err, &reply) || reply.Code != want || want == api.CodeHeld && reply.Hold != id {
				t.Fatalf("key %s: want %s, got %v", w.req.Key, want, err)
			}
		}
	}
	s.do(s.fs.Close())
	checkAnswers(api.CodeHeld)
	done, err := apitest.Settle(bg, owner, id, true)
	s.do(err)
	if done != (api.HoldResult{Stale: 1}) || len(s.holds()) != 0 {
		t.Fatalf("late approval: %+v, holds %v", done, s.holds())
	}
	checkAnswers(api.CodeStale)
	// A missing hold alone is not a decision. Lose the first lookup and
	// make sure the exact receipt survives another restart.
	answers.fail.Store(errDown)
	s.open()
	s.waitFor("retry after unavailable lookup", func() bool {
		s.fs.mu.Lock()
		defer s.fs.mu.Unlock()
		return len(s.fs.withdrawals) == 1 && !s.fs.withdrawals[0].next.IsZero()
	})
	s.do(s.fs.Close())
	waiting, err := Waiting(s.dir)
	s.do(err)
	if len(waiting) != 1 || waiting[0] != "review.txt" {
		t.Fatalf("lost receipt after unavailable lookup: %v", waiting)
	}
	answers.fail.Store(nil)
	s.open()
	s.waitFor("news", s.fs.current.Load)
	left := s.settle()
	want := map[string]string{"final.txt": "seed"}
	equal(t, "here", s.tree(), want)
	equal(t, "drive", s.drive(), want)
	history, err := owner.History(bg, api.HistoryOptions{})
	s.do(err)
	seed := made.Results[0].Entry
	if history.More || len(history.Changes) != 2 || history.Changes[0].Kind != api.OpMove ||
		history.Changes[0].Entry.ID != seed.ID || history.Changes[0].Entry.CID != seed.CID {
		t.Fatalf("history: %+v", history)
	}
	if st := s.fs.Status(); left != 0 || st.Unsent != 0 || len(st.Problems) != 0 {
		t.Fatalf("no approvals left, Flush left %d: %+v", left, st)
	}
	checkAnswers(api.CodeStale)
	s.do(s.fs.Close())
	waiting, err = Waiting(s.dir)
	s.do(err)
	if len(waiting) != 0 {
		t.Fatalf("still waiting on disk: %v", waiting)
	}
	s.open()
	s.waitFor("news", s.fs.current.Load)
	s.flush()
	equal(t, "after restart", s.tree(), want)
}
