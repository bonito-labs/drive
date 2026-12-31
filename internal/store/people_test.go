package store

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func (s *Store) signedIn(t *testing.T, secret string) *Account {
	t.Helper()
	a, err := s.Account(secret, "")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func made(t *testing.T, a *Account, label string, kind api.TokenKind) (*Account, string) {
	t.Helper()
	token, err := a.CreateToken(t.Context(), api.TokenRequest{Label: label, Kind: kind})
	if err != nil {
		t.Fatal(err)
	}
	return a.s.signedIn(t, token.Secret), token.Info.ID
}

func labels(t *testing.T, a *Account) []string {
	t.Helper()
	tokens, err := a.Tokens(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, token := range tokens {
		out = append(out, token.Label)
	}
	slices.Sort(out)
	return out
}

func TestRevokingEndsWhatWasMade(t *testing.T) {
	s, laptop, _ := timed(t)
	first, err := laptop.Me(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	stolen, stolenID := made(t, laptop, "stolen", api.DeviceToken)
	made(t, stolen, "its agent", api.AgentToken)
	hidden, _ := made(t, stolen, "hidden", api.DeviceToken)
	made(t, hidden, "hidden agent", api.AgentToken)
	made(t, laptop, "good agent", api.AgentToken)
	if _, err := laptop.RevokeToken(t.Context(), stolenID); err != nil {
		t.Fatal(err)
	}
	if got := labels(t, laptop); !slices.Equal(got, []string{"good agent", "laptop"}) {
		t.Fatalf("left: %q", got)
	}

	// Ending the token that let this computer in keeps this computer.
	phone, _ := made(t, laptop, "phone", api.DeviceToken)
	made(t, phone, "phone agent", api.AgentToken)
	if _, err := phone.RevokeToken(t.Context(), first.Token.ID); err != nil {
		t.Fatal(err)
	}
	if got := labels(t, phone); !slices.Equal(got, []string{"phone", "phone agent"}) {
		t.Fatalf("left: %q", got)
	}

	// A computer that signs out keeps what it made, for the one above to end.
	tablet, _ := made(t, phone, "tablet", api.DeviceToken)
	me, err := phone.Me(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := phone.RevokeToken(t.Context(), me.Token.ID); err != nil {
		t.Fatal(err)
	}
	if got := labels(t, tablet); !slices.Equal(got, []string{"phone agent", "tablet"}) {
		t.Fatalf("left: %q", got)
	}
	middle, middleID := made(t, tablet, "middle", api.DeviceToken)
	made(t, middle, "far", api.DeviceToken)
	if _, err := middle.RevokeToken(t.Context(), middleID); err != nil {
		t.Fatal(err)
	}
	if err := tablet.s.write(t.Context(), func(x *txn) error {
		var above string
		_, err := x.get(`SELECT parent FROM tokens WHERE label = 'far'`, nil, &above)
		if self, _ := tablet.Me(t.Context()); above != self.Token.ID {
			t.Errorf("made by a computer that signed out, it is now below %q", above)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := count(t, s, "grants"); n != 0 {
		t.Fatalf("%d grants in the database", n)
	}
}

func TestRemoveUser(t *testing.T) {
	s, boss, _ := timed(t)
	ctx := t.Context()
	if _, err := boss.CreateDrive(ctx, "Drive"); err != nil {
		t.Fatal(err)
	}
	drives, err := boss.Drives(ctx)
	if err != nil {
		t.Fatal(err)
	}
	invite, err := boss.CreateInvite(ctx, drives[0].ID, api.Editor, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, joined, err := s.Join(ctx, invite.URL, nil, "Bea", "bea's laptop")
	if err != nil {
		t.Fatal(err)
	}
	bea := s.signedIn(t, joined.Secret)
	who, err := bea.Me(ctx)
	if err != nil {
		t.Fatal(err)
	}
	own, err := bea.CreateDrive(ctx, "Bea's own")
	if err != nil {
		t.Fatal(err)
	}
	agent, _ := made(t, bea, "agent", api.AgentToken)
	shared, err := agent.Open(ctx, drives[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := shared.Watch(ctx, 1<<40)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bea.Users(ctx); api.CodeOf(err) != api.CodeForbidden {
		t.Fatal("someone who is not the admin listed people:", err)
	}
	if err := bea.RemoveUser(ctx, who.User.ID); api.CodeOf(err) != api.CodeForbidden {
		t.Fatal("someone who is not the admin removed a person:", err)
	}
	bossAgent, _ := made(t, boss, "boss agent", api.AgentToken)
	if err := bossAgent.RemoveUser(ctx, who.User.ID); api.CodeOf(err) != api.CodeForbidden {
		t.Fatal("an agent removed a person:", err)
	}

	// Someone who may only read brings no data of their own.
	if err := boss.SetMember(ctx, drives[0].ID, who.User.ID, api.Viewer); err != nil {
		t.Fatal(err)
	}
	if err := bea.DeleteDrive(ctx, own.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := bea.CreateDrive(ctx, "Free storage"); api.CodeOf(err) != api.CodeForbidden {
		t.Fatal("a viewer made a drive:", err)
	}

	// Out of every drive, but still a person here.
	if err := boss.RemoveMember(ctx, drives[0].ID, who.User.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := bea.CreateDrive(ctx, "Free storage"); api.CodeOf(err) != api.CodeForbidden {
		t.Fatal("someone in no drive made one:", err)
	}
	if err := boss.SetMember(ctx, drives[0].ID, who.User.ID, api.Editor); err != nil {
		t.Fatal(err)
	}
	if own, err = bea.CreateDrive(ctx, "Bea's own"); err != nil {
		t.Fatal(err)
	}

	if err := boss.RemoveUser(ctx, who.User.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case _, open := <-stream:
		if open {
			t.Fatal("the stream goes on")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the stream of a removed person is still open")
	}
	for name, a := range map[string]*Account{"device": bea, "agent": agent} {
		if _, err := a.Me(ctx); api.CodeOf(err) != api.CodeUnauthorized {
			t.Errorf("the %s still works: %v", name, err)
		}
	}
	users, err := boss.Users(ctx)
	if err != nil || len(users) != 1 {
		t.Fatal(users, err)
	}
	left, err := boss.Members(ctx, own.ID)
	if err != nil || len(left) != 1 || left[0].User.Name != "Boss" || left[0].Role != api.Owner {
		t.Fatal("their drive has no owner:", left, err)
	}
	if err := boss.RemoveUser(ctx, users[0].ID); api.CodeOf(err) != api.CodeInvalid {
		t.Fatal("the admin removed themselves:", err)
	}
}

func TestFirstUseShowsAtOnce(t *testing.T) {
	s, laptop, _ := timed(t)
	agent, id := made(t, laptop, "agent", api.AgentToken)
	if _, err := agent.Me(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		time.Sleep(20 * time.Millisecond)
		tokens, err := laptop.Tokens(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, token := range tokens {
			if token.ID == id && token.LastUsed != nil {
				return
			}
		}
	}
	t.Fatal("still shown as not used, in the store ", s.dir)
}

// What the store writes by itself must not keep it from closing.
func TestCloseWhileWritingByItself(t *testing.T) {
	t.Parallel()
	for range 30 {
		s := fresh(t)
		owner, err := s.Setup(t.Context(), "Boss", "laptop")
		if err != nil {
			t.Fatal(err)
		}
		a := s.signedIn(t, owner.Secret)
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				s.used.mark(fmt.Sprint("tok_", i), time.Now())
				a.Me(bg)
				s.write(bg, func(*txn) error { return nil })
			})
		}
		done := make(chan error, 1)
		go func() { done <- s.Close() }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the store does not close")
		}
		wg.Wait()
	}
}

func TestInvitesEndWithTheirMaker(t *testing.T) {
	s, laptop, c := timed(t)
	info, err := laptop.CreateDrive(bg, "Work")
	if err != nil {
		t.Fatal(err)
	}
	invite := func(by *Account, ttl time.Duration) string {
		t.Helper()
		i, err := by.CreateInvite(bg, info.ID, api.Editor, ttl)
		if err != nil {
			t.Fatal(err)
		}
		return i.URL
	}
	works := func(code string) bool {
		_, err := s.PreviewInvite(bg, code)
		return err == nil
	}
	stolen, stolenID := made(t, laptop, "stolen", api.DeviceToken)
	hidden, _ := made(t, stolen, "hidden", api.DeviceToken)
	made(t, stolen, "agent", api.AgentToken)
	invite(stolen, time.Hour)
	c(2 * time.Hour) // that one is over, and does not count
	bad, worse, good := invite(stolen, 0), invite(hidden, 0), invite(laptop, 0)
	if ends, err := laptop.EndsWith(bg, stolenID); err != nil || ends != (api.Ended{Invites: 2}) || !works(bad) || !works(worse) {
		t.Fatalf("a look at what would end says %+v, %v", ends, err)
	}
	ended, err := laptop.RevokeToken(bg, stolenID)
	if err != nil || ended != (api.Ended{Invites: 2}) {
		t.Fatalf("%+v, %v", ended, err)
	}
	if works(bad) || works(worse) || !works(good) {
		t.Fatalf("after the end of the device: its invitation %v, that of the device it let in %v, another %v", works(bad), works(worse), works(good))
	}

	// One from before the server kept the maker ends with any computer of its person.
	old := invite(laptop, 0)
	if err := s.write(bg, func(x *txn) error { return x.exec(`UPDATE invites SET token = '' WHERE hash = ?`, hashSecret(old)) }); err != nil {
		t.Fatal(err)
	}
	_, tabletID := made(t, laptop, "tablet", api.DeviceToken)
	if ended, err := laptop.RevokeToken(bg, tabletID); err != nil || ended.Invites != 1 || works(old) || !works(good) {
		t.Fatalf("%+v, %v", ended, err)
	}
}

func TestDrivesTellTheRole(t *testing.T) {
	s, boss, _ := timed(t)
	ctx := t.Context()
	drive, err := boss.CreateDrive(ctx, "Drive")
	if err != nil {
		t.Fatal(err)
	}
	invite, err := boss.CreateInvite(ctx, drive.ID, api.Viewer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, joined, err := s.Join(ctx, invite.URL, nil, "Bea", "bea's laptop")
	if err != nil {
		t.Fatal(err)
	}
	for want, who := range map[api.Role]*Account{api.Owner: boss, api.Viewer: s.signedIn(t, joined.Secret)} {
		drives, err := who.Drives(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(drives) != 1 || drives[0].Role != want {
			t.Errorf("drives = %+v, want one with the role %s", drives, want)
		}
	}
}
