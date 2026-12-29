package vfs

import (
	"errors"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// The owner can lift the rule without deciding an earlier request. Once
// the new save lands, approving that request would bring back the draft.
func TestResaveAfterRuleLifted(t *testing.T) {
	const path = "notes.txt"
	for _, when := range []string{"pending", "after restart", "shared"} {
		t.Run(when, func(t *testing.T) {
			s := newMixedRig(t, []string{path}, path)
			s.do(s.save(path, "draft"))
			s.waitFor("held edit", func() bool { return s.held(path) != "" })
			id := s.held(path)
			if when == "after restart" {
				s.reopen()
			}
			if when == "shared" {
				s.wire.mu.Lock()
				q := s.wire.saves[0]
				s.wire.mu.Unlock()
				q.Key, q.Session = api.NewKey(), "second"
				_, err := s.agent.Commit(bg, q)
				var held *api.Error
				if !errors.As(err, &held) || held.Code != api.CodeHeld || held.Hold != id {
					t.Fatalf("second save did not share the request: %v", err)
				}
			}
			rules, err := s.owner.Rules(bg)
			s.do(err)
			_, err = s.owner.SetRules(bg, api.Rules{Rev: rules.Rev})
			s.do(err)
			s.do(s.save(path, "finished"))
			if left := s.settle(); when != "shared" && left != 0 {
				t.Errorf("%d changes still waiting", left)
			}
			want := map[string]string{path: "finished"}
			equal(t, "replacement", s.drive(), want)
			if when == "shared" {
				s.check("still pending", s.holds()[path], id)
				_, err = apitest.Settle(bg, s.owner, id, false)
				s.do(err)
			} else if _, err = apitest.Settle(bg, s.owner, id, true); api.CodeOf(err) != api.CodeNotFound {
				t.Errorf("old request could still be approved: %v", err)
			}
			equal(t, "after decision", s.drive(), want)
			s.check("remaining holds", s.asked(), "")
			history, err := s.owner.Changes(bg, 0, 10)
			s.do(err)
			if got := len(history.Changes); got != 2 || history.More {
				t.Errorf("got %d changes, want just the original and replacement", got)
			}
		})
	}
}

func TestRefusedReplacementKeepsPendingEdit(t *testing.T) {
	const path = "notes.txt"
	s := newMixedRig(t, []string{path}, path)
	s.do(s.save(path, "draft"))
	s.waitFor("held edit", func() bool { return s.held(path) != "" })
	id := s.held(path)
	rules, err := s.owner.Rules(bg)
	s.do(err)
	rules.Rules[0].Effect = api.RuleRefuse
	_, err = s.owner.SetRules(bg, api.Rules{Rev: rules.Rev, Rules: rules.Rules})
	s.do(err)
	s.do(s.save(path, "unsent"))
	if left := s.settle(); left != 1 {
		t.Fatalf("got %d unsent changes, want one", left)
	}
	s.check("still pending", s.holds()[path], id)
	equal(t, "here", s.tree(), map[string]string{path: "unsent"})
	equal(t, "drive", s.drive(), map[string]string{path: path})
}
