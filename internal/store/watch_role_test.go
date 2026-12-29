package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestWatchRole(t *testing.T) {
	s, owner, root := owned(t, t.TempDir(), nil)
	defer s.Close()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	info, err := root.Info(ctx)
	must(t, err)
	invite, err := owner.CreateInvite(ctx, info.ID, api.Editor, time.Hour)
	must(t, err)
	_, joined, err := s.Join(ctx, invite.URL, nil, "Bea", "tablet")
	must(t, err)
	guest := s.signedIn(t, joined.Secret)
	me, err := guest.Me(ctx)
	must(t, err)
	shared, err := guest.Open(ctx, info.ID)
	must(t, err)
	access, other := make(chan struct{}, 1), make(chan struct{}, 1)
	changes, err := shared.(*Drive).WatchRole(ctx, info.Seq, access)
	must(t, err)
	owners, err := root.(*Drive).WatchRole(ctx, info.Seq, other)
	must(t, err)

	// The seq can be pending when the role changes. Neither notification
	// should swallow the other, even for a promotion that preserves write.
	for i, role := range []api.Role{api.Owner, api.Editor, api.Viewer} {
		saved := save(t, root, fmt.Sprintf("change-%d.txt", i), 0, text("update"))
		must(t, owner.SetMember(ctx, info.ID, me.User.ID, role))
		select {
		case <-access:
		case <-time.After(3 * time.Second):
			t.Fatalf("no role signal for %s", role)
		}
		select {
		case seq := <-changes:
			if seq != saved.Rev {
				t.Fatalf("got change %d, want %d", seq, saved.Rev)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("lost file change")
		}
	}

	// Removing access ends the stream. The other member gets no role signal.
	must(t, owner.RemoveMember(ctx, info.ID, me.User.ID))
	select {
	case seq, open := <-changes:
		if open {
			t.Fatalf("unexpected change %d after removal", seq)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("watch is still open after removal")
	}
	stop()
	for range owners {
	}
	if len(other) != 0 || len(access) != 0 {
		t.Fatal("unexpected role signal")
	}
}
