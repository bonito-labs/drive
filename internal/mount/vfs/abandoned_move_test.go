package vfs

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// Only the other writer may add a second key to this hold. A mount that
// keeps resending the move must not turn a private hold into a shared one.
type onceToNew struct {
	api.Drive
	first    atomic.Pointer[api.CommitRequest]
	repeated atomic.Bool
}

func (d *onceToNew) Commit(ctx context.Context, q api.CommitRequest) (api.CommitResult, error) {
	for _, op := range q.Ops {
		if op.Kind == api.OpMove && op.To == "new" && !d.first.CompareAndSwap(nil, &q) {
			d.repeated.Store(true)
			return api.CommitResult{}, errDown
		}
	}
	return d.Drive.Commit(ctx, q)
}

func TestAbandonedMove(t *testing.T) {
	for _, from := range []string{"a.txt", "box"} {
		for _, to := range []string{from, "free"} {
			for _, mode := range []struct {
				name            string
				restart, shared bool
			}{
				{"open", false, false}, {"reopen", true, false},
				{"open_shared", false, true}, {"reopen_shared", true, true},
			} {
				t.Run(from+" to "+to+" "+mode.name, func(t *testing.T) {
					checkAbandonedMove(t, from, to, mode.restart, mode.shared)
				})
			}
		}
	}
}

func checkAbandonedMove(t *testing.T, from, to string, restart, shared bool) {
	m := apitest.NewMem("team")
	who := actor("ada")
	who.Kind = api.AgentToken
	agent := m.Open(apitest.Grant{Actor: who})
	peer := m.Open(apitest.Grant{Actor: who}) // another session of the same actor can share the hold
	owner := m.Open(apitest.Grant{Actor: actor("olga"), Owner: true})
	d := &onceToNew{Drive: agent}
	s := &splitRig{agent: agent, owner: owner}
	s.rig = &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: d}}
	_, err := owner.SetRules(bg, api.Rules{Rules: []api.Rule{{
		ID: "own", What: []api.Act{api.ActCreate}, Where: []string{"new"}, Effect: api.RuleHold,
	}}})
	s.do(err)
	s.open()
	t.Cleanup(func() { s.fs.Close() })
	s.do(s.save("a.txt", "A"))
	s.do(s.mkdir("box"))
	s.do(s.save("box/b.txt", "B"))
	s.flush()

	// Start with a clean journal of already synced files.
	s.do(s.fs.Close())
	s.open()
	s.waitFor("news", s.fs.current.Load)
	tree := func(name string) map[string]string {
		if from == "box" {
			return map[string]string{"a.txt": "A", name + "/": "", name + "/b.txt": "B"}
		}
		return map[string]string{name: "A", "box/": "", "box/b.txt": "B"}
	}
	s.do(s.move(from, "new"))
	left := s.settle()
	q, holds := d.first.Load(), s.holds()
	id := holds["new"]
	if left != 1 || q == nil || len(q.Ops) != 1 || len(holds) != 1 || id == "" || q.Key == "" {
		t.Fatalf("move left %d, holds %v", left, holds)
	}
	answer := func(writer api.Drive, req api.CommitRequest) *api.Error {
		t.Helper()
		hash, err := req.RequestHash()
		s.do(err)
		_, err = writer.Commit(bg, api.CommitRequest{Key: req.Key, AnswerFor: hash[:]})
		var e *api.Error
		if !errors.As(err, &e) {
			t.Fatalf("key %s: %v", req.Key, err)
		}
		return e
	}
	pending := func(writer api.Drive, req api.CommitRequest) {
		t.Helper()
		if e := answer(writer, req); e.Code != api.CodeHeld || e.Hold != id {
			t.Fatalf("key %s: %s hold %q, want held %s", req.Key, e.Code, e.Hold, id)
		}
	}
	pending(agent, *q)
	other := api.CommitRequest{Key: api.NewKey(), Session: "other", Ops: q.Ops}
	if shared {
		if other.Key == q.Key {
			t.Fatal("writers need distinct request keys")
		}
		_, err := peer.Commit(bg, other)
		if api.CodeOf(err) != api.CodeHeld {
			t.Fatalf("other writer: %v", err)
		}
		pending(peer, other)
	}
	if restart {
		s.do(s.fs.Close())
		s.open()
		s.waitFor("news", s.fs.current.Load)
		pending(agent, *q)
	}

	equal(t, "waiting here", s.tree(), tree("new"))
	equal(t, "waiting on drive", s.drive(), tree(from))
	s.do(s.move("new", to))
	left = s.settle()
	s.do(s.fs.catchUp(bg))
	if d.repeated.Load() {
		t.Fatal("mount tried to resubmit the original move")
	}
	equal(t, "here", s.tree(), tree(to))
	equal(t, "drive", s.drive(), tree(to))
	if shared {
		equal(t, "shared hold", s.holds(), holds)
		pending(agent, *q)
		pending(peer, other)
		return
	}
	if problems := s.fs.Status().Problems; len(problems) != 0 {
		t.Errorf("obsolete move still reported: %v", problems)
	}
	e := answer(agent, *q)
	if left != 0 || len(s.holds()) != 0 || e.Code != api.CodeForbidden || e.Withdrawn != id {
		t.Errorf("key %s: %s hold %q withdrawn %q, left %d; want withdrawn %s", q.Key, e.Code, e.Hold, e.Withdrawn, left, id)
	}
	// Even a late yes on the original question cannot undo the second rename.
	done, err := apitest.Settle(bg, owner, id, true)
	if api.CodeOf(err) != api.CodeNotFound {
		t.Errorf("late approval: %+v, %v", done, err)
	}
	s.do(s.fs.catchUp(bg))
	equal(t, "after late approval here", s.tree(), tree(to))
	equal(t, "after late approval on drive", s.drive(), tree(to))
}
