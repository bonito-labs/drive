package store

import (
	"errors"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// A sequence jump must carry the request for the current contents with it,
// but never make an obsolete request current again.
func reviewRequests(t *testing.T, a *Account, d api.Drive) func(*Account) {
	t.Helper()
	writer, _ := made(t, a, "proofreader", api.AgentToken)
	ask := func(name string, editAgain bool) string {
		t.Helper()
		draft, in := drafted(t, writer, d, name)
		edit := save(t, in, "plan.txt", 0, text("ready"))
		must(t, writer.AskDraft(bg, draft.ID, api.AskRequest{Seq: edit.Rev}))
		if editAgain {
			save(t, in, "plan.txt", edit.Rev, text("revised"))
		}
		return draft.ID
	}
	current, obsolete := ask("current", false), ask("obsolete", true)
	before, err := a.ReviewDraft(bg, current)
	if err != nil || before.Asked == nil || before.Asked.Seq != before.Seq {
		t.Fatalf("missing source request: %+v, %v", before.Asked, err)
	}
	if other, err := a.ReviewDraft(bg, obsolete); err != nil || other.Asked != nil {
		t.Fatalf("source request should be obsolete: %+v, %v", other.Asked, err)
	}

	return func(owner *Account) {
		t.Helper()
		after, err := owner.ReviewDraft(bg, current)
		if err != nil || after.Seq != before.Seq+seqJump {
			t.Fatalf("review sequence = %d, want %d, err %v", after.Seq, before.Seq+seqJump, err)
		}
		if after.Asked == nil || after.Asked.Seq != after.Seq || after.Asked.By != before.Asked.By || !after.Asked.Time.Equal(before.Asked.Time) {
			t.Errorf("pending review at %d: got %+v, was %+v", after.Seq, after.Asked, before.Asked)
		}
		if other, err := owner.ReviewDraft(bg, obsolete); err != nil || other.Asked != nil {
			t.Errorf("obsolete request revived: %+v, %v", other.Asked, err)
		}
	}
}

func TestRestoreKeepsAReviewRequest(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	check := reviewRequests(t, a, d)
	check(restored(t, s, a, t.TempDir()))
}

func TestReplicaTakeOverKeepsPendingReview(t *testing.T) {
	l := lead(t)
	check := reviewRequests(t, l.a, l.d)
	r := replica(t, t.TempDir(), ReplicaOptions{})
	l.settle(r)
	must(t, l.s.Close())
	must(t, r.TakeOver(bg, Settings{}))
	s := open(t, r.dir)
	defer s.Close()
	owner, err := s.Account(l.secret, "")
	must(t, err)
	check(owner)
}

func TestTakeBackKeepsAReviewRequest(t *testing.T) {
	l := lead(t)
	check := reviewRequests(t, l.a, l.d)
	r := replica(t, moveTarget(t), ReplicaOptions{Replace: true})
	move := quick
	move.Move = true
	k := connect(t, l.s, r, nil, move)
	defer k.cancel()
	must(t, l.s.HandOver(bg, k.copy, there1))
	if sent, received := k.wait(); sent != nil && !errors.As(sent, new(*MovedError)) || !errors.Is(received, ErrLeads) {
		t.Fatal(sent, received)
	}
	must(t, l.s.Close())
	must(t, TakeBack(bg, l.s.dir, true))
	s := open(t, l.s.dir)
	defer s.Close()
	owner, err := s.Account(l.secret, "")
	must(t, err)
	check(owner)
}
