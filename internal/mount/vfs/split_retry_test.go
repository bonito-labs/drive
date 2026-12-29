package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// A lost retry_each leaves no receipt. Replaying the pair after the rule
// changes would publish the deleted file, even if a later delete hides it.
func TestSplitRetryAfterRuleRemoval(t *testing.T) {
	s := newSplitRig(t, "drop.txt", "keep.txt")
	s.wire.lose = true
	s.together("drop.txt", "keep.txt")
	s.waitFor("lost reply", func() bool {
		return s.wire.sent() != "" && s.fs.Status().State == Offline
	})
	s.rig.drive.partition(true)
	s.do(s.remove("drop.txt"))
	s.do(s.save("keep.txt", "edited"))
	rules, err := s.owner.Rules(bg)
	s.do(err)
	_, err = s.owner.SetRules(bg, api.Rules{Rev: rules.Rev})
	s.do(err)
	s.wire.mu.Lock()
	s.wire.lose = false
	s.wire.mu.Unlock()
	s.rig.drive.partition(false)
	s.flush()

	page, err := s.owner.Changes(bg, 0, 10)
	s.do(err)
	if page.More || len(page.Changes) != 1 || page.Changes[0].Entry.Path != "keep.txt" || len(s.holds()) != 0 {
		t.Fatalf("sent %s, history %s, holds %v", s.wire.sent(), kinds(page.Changes), s.holds())
	}
	e := page.Changes[0].Entry
	data, err := apitest.ReadAll(bg, s.owner, e.ID, e.Rev)
	s.do(err)
	s.check("survivor", string(data), "edited")
}
