package vfs

import (
	"path/filepath"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// A late answer must not put a removed file back in the journal. Otherwise
// opening the drive again turns it into a conflict copy and asks a second time.
func TestRemovedBeforeApprovalRequestArrives(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	ada := actor("ada")
	ada.Kind = api.AgentToken
	owner := m.Open(apitest.Grant{Actor: actor("olga"), Owner: true})
	_, err := owner.SetRules(bg, api.Rules{Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActCreate}, Effect: api.RuleHold}}})
	if err != nil {
		t.Fatal(err)
	}
	line := &lossy{Drive: m.Open(apitest.Grant{Actor: ada}), takes: true}
	r := &rig{t: t, name: "ada", dir: filepath.Join(t.TempDir(), "ada"), drive: &flaky{name: "ada", Drive: line}}
	r.open()
	t.Cleanup(func() { r.fs.Close() })

	line.lose.Store(1 << 40)
	r.do(r.save("new.txt", "first\n"))
	r.waitFor("the save", func() bool { return line.asked.Load() != nil })
	holds, err := owner.Holds(bg)
	r.do(err)
	if len(holds) != 1 {
		t.Fatalf("expected one request, got %+v", holds)
	}
	r.do(r.remove("new.txt"))
	line.lose.Store(0)
	r.flush()
	r.do(r.fs.Close())
	pending, err := owner.Holds(bg)
	r.do(err)
	if len(pending) != 0 {
		_, err = apitest.Settle(bg, owner, holds[0].ID, false)
		r.do(err)
	}

	r.open()
	r.waitFor("the news", r.fs.current.Load)
	equal(t, "after reopening", r.tree(), map[string]string{})
	r.flush()
	if holds, err := owner.Holds(bg); err != nil || len(holds) != 0 {
		t.Fatalf("asked again: %+v, %v", holds, err)
	}
}
