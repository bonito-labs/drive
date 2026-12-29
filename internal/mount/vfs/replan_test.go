package vfs

import (
	"errors"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// A refusal with any mark is still a person's decision on older drives.
// Replanning can only take back this exact request.
func TestReplanFolderWithoutDecision(t *testing.T) {
	m := apitest.NewMem("team")
	s := &splitRig{agent: m.Open(apitest.Grant{Actor: actor("ada")}), owner: m.Open(apitest.Grant{Actor: actor("olga"), Owner: true})}
	s.wire = &splitWire{Drive: s.agent}
	s.rig = &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: s.wire}}
	_, err := s.owner.SetRules(bg, api.Rules{Rules: []api.Rule{{
		ID: "own", Who: []api.TokenKind{api.DeviceToken}, What: []api.Act{api.ActCreate}, Where: []string{"box/*.txt"}, Effect: api.RuleHold,
	}}})
	s.do(err)
	s.open()
	t.Cleanup(func() { s.fs.Close() })
	func() {
		s.fs.order.Lock()
		defer s.fs.order.Unlock()
		s.atOnce(s.mkdir("box"), s.save("box/a.txt", "A"))
	}()
	if left := s.settle(); left != 1 || s.asked() != "box/a.txt" {
		t.Fatalf("left %d, holds %v", left, s.asked())
	}
	batch := s.wire.saves[0]
	if len(batch.Ops) != 2 || batch.Ops[0].Kind != api.OpMkdir {
		t.Fatalf("expected folder and file, got %s", s.commits())
	}
	hash, err := batch.RequestHash()
	s.do(err)
	_, err = s.agent.Commit(bg, api.CommitRequest{Key: batch.Key, AnswerFor: hash[:]})
	var e *api.Error
	if !errors.As(err, &e) || e.Code != api.CodeForbidden || e.Withdrawn == "" || s.wire.settled != 0 {
		t.Fatalf("expected conditional withdrawal, got %v and %d decisions", err, s.wire.settled)
	}
	s.approveAll()
	equal(t, "drive", s.drive(), map[string]string{"box/": "", "box/a.txt": "A"})
}
