package vfs

import (
	"errors"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// A device can decide a shared hold, but replanning a batch is not a decision.
func TestFolderSplitKeepsOtherSession(t *testing.T) {
	m := apitest.NewMem("team")
	owner := m.Open(apitest.Grant{Actor: actor("olga"), Owner: true})
	s := &splitRig{rig: newRig(t, m, "ada"), owner: owner}
	_, err := owner.SetRules(bg, api.Rules{Rules: []api.Rule{{
		ID: "own", Who: []api.TokenKind{api.DeviceToken}, What: []api.Act{api.ActCreate}, Where: []string{"box/*.txt"}, Effect: api.RuleHold,
	}}})
	s.do(err)
	writer := s.rig.drive.Drive
	var batch, peer api.CommitRequest
	var shared string
	s.rig.drive.ops = func(q api.CommitRequest) {
		if batch.Key != "" {
			return
		}
		batch = q
		peer = api.CommitRequest{Key: api.NewKey(), Session: "peer", Ops: q.Ops}
		var held *api.Error
		if _, err := writer.Commit(bg, peer); errors.As(err, &held) && held.Code == api.CodeHeld {
			shared = held.Hold
		}
	}
	func() {
		s.fs.order.Lock()
		defer s.fs.order.Unlock()
		s.do(s.mkdir("box"))
		s.do(s.save("box/a.txt", "A"))
		s.do(s.save("box/b.txt", "B"))
		s.push()
	}()
	if left := s.settle(); left != 2 || shared == "" || len(batch.Ops) != 3 || batch.Ops[0].Kind != api.OpMkdir {
		t.Fatalf("left %d, hold %q, batch %+v", left, shared, batch.Ops)
	}
	for _, q := range []api.CommitRequest{peer, batch} {
		hash, err := q.RequestHash()
		s.do(err)
		var held *api.Error
		_, err = writer.Commit(bg, api.CommitRequest{Key: q.Key, AnswerFor: hash[:]})
		if !errors.As(err, &held) || held.Code != api.CodeHeld || held.Hold != shared {
			t.Fatalf("session %q lost shared hold %s before a decision: %v", q.Session, shared, err)
		}
	}
	holds := s.holds()
	s.check("shared", holds["box/a.txt+box/b.txt"], shared)
	for _, id := range []string{shared, holds["box/b.txt"]} {
		_, err := apitest.Settle(bg, owner, id, false)
		s.do(err)
	}
	s.approve(holds["box/a.txt"])
	if left := s.settle(); left != 1 || len(s.holds()) != 0 {
		t.Fatalf("left %d, holds %v", left, s.holds())
	}
	equal(t, "drive", s.drive(), map[string]string{"box/": "", "box/a.txt": "A"})
	equal(t, "mount", s.tree(), map[string]string{"box/": "", "box/a.txt": "A", "box/b.txt": "B"})
}
