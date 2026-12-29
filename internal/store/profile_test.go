package store

import (
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestRenameMeOnlyChangesTheCaller(t *testing.T) {
	ctx := t.Context()
	s, boss, _ := timed(t)
	owner, err := boss.Me(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Older servers can have two people with the same display name.
	viewer, err := s.AddUser(ctx, api.User{Name: owner.User.Name})
	if err != nil {
		t.Fatal(err)
	}
	device, err := s.Issue(ctx, viewer.ID, api.TokenRequest{Label: "phone", Kind: api.DeviceToken})
	if err != nil {
		t.Fatal(err)
	}
	phone := s.signedIn(t, device.Secret)
	drive, err := boss.CreateDrive(ctx, "Work")
	if err != nil {
		t.Fatal(err)
	}
	if err := boss.SetMember(ctx, drive.ID, viewer.ID, api.Viewer); err != nil {
		t.Fatal(err)
	}
	req := api.NameChange{User: viewer.ID, Previous: viewer.Name, Name: viewer.Name}
	if got, err := phone.RenameMe(ctx, req); err != nil || got != viewer {
		t.Fatalf("keeping a shared name: %+v, %v", got, err)
	}
	if _, err := boss.RenameMe(ctx, req); api.CodeOf(err) != api.CodeStale {
		t.Fatalf("keeping the same name after switching accounts: %v", err)
	}
	req.Name = "Bea"
	if _, err := boss.RenameMe(ctx, req); api.CodeOf(err) != api.CodeStale {
		t.Fatalf("changing a name after switching accounts: %v", err)
	}
	for _, kind := range []api.TokenKind{api.AgentToken, api.SandboxToken} {
		agent, _ := made(t, phone, string(kind), kind)
		if _, err := agent.RenameMe(ctx, req); api.CodeOf(err) != api.CodeForbidden {
			t.Fatalf("rename by %s: %v", kind, err)
		}
	}
	got, err := phone.RenameMe(ctx, req)
	viewer.Name = req.Name
	if err != nil || got != viewer {
		t.Fatalf("rename returned %+v, %v; want %+v", got, err, viewer)
	}
	members, err := boss.Members(ctx, drive.ID)
	if err != nil || len(members) != 2 ||
		!slices.Contains(members, api.Membership{User: viewer, Role: api.Viewer}) ||
		!slices.Contains(members, api.Membership{User: owner.User, Role: api.Owner}) {
		t.Fatalf("members after rename: %+v, %v", members, err)
	}
	if err := boss.RemoveUser(ctx, viewer.ID); err != nil {
		t.Fatal(err)
	}
	req.Previous, req.Name = viewer.Name, "Beatrice"
	if _, err := phone.RenameMe(ctx, req); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatalf("removed person: %v", err)
	}
}

func TestRenameMeNameRules(t *testing.T) {
	ctx := t.Context()
	s, boss, _ := timed(t)
	me, err := boss.Me(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddUser(ctx, api.User{Name: "Zoë"}); err != nil {
		t.Fatal(err)
	}
	user := me.User
	for _, req := range []api.NameChange{
		{Previous: user.Name, Name: "Alex"},
		{User: user.ID, Name: "Alex"},
	} {
		if _, err := boss.RenameMe(ctx, req); api.CodeOf(err) != api.CodeInvalid {
			t.Errorf("missing edit information: %v", err)
		}
	}
	rename := func(name string) (api.User, error) {
		return boss.RenameMe(ctx, api.NameChange{User: user.ID, Previous: user.Name, Name: name})
	}
	for _, name := range []string{"", "  ", " You ", "SOMEONE", "a\nb", "a\u202eb", "\xff", strings.Repeat("é", 101)} {
		if _, err := rename(name); api.CodeOf(err) != api.CodeInvalid {
			t.Errorf("name %q: %v", name, err)
		}
	}
	if _, err := rename(" ZOE\u0308 "); api.CodeOf(err) != api.CodeExists {
		t.Errorf("another person's name after folding: %v", err)
	}
	for _, name := range []string{" BOSS ", strings.Repeat("é", 100)} {
		got, err := rename(name)
		user.Name = strings.TrimSpace(name)
		if err != nil || got != user {
			t.Fatalf("rename returned %+v, %v; want %+v", got, err, user)
		}
	}
}

func TestRenameMeConcurrentEdits(t *testing.T) {
	ctx := t.Context()
	_, laptop, _ := timed(t)
	phone, _ := made(t, laptop, "phone", api.DeviceToken)
	me, err := laptop.Me(ctx)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	type result struct {
		user api.User
		err  error
	}
	results := make(chan result, 2)
	save := func(device *Account, name string) {
		<-start
		u, err := device.RenameMe(ctx, api.NameChange{User: me.User.ID, Previous: me.User.Name, Name: name})
		results <- result{u, err}
	}
	go save(laptop, "Ari")
	go save(phone, "Sam")
	close(start)
	win, lose := <-results, <-results
	if win.err != nil {
		win, lose = lose, win
	}
	if win.err != nil || api.CodeOf(lose.err) != api.CodeStale {
		t.Fatalf("want one saved and one stale, got %v and %v", win.err, lose.err)
	}
	current, err := phone.Me(ctx)
	if err != nil || current.User != win.user {
		t.Fatalf("saved %+v, phone sees %+v, %v", win.user, current.User, err)
	}
	for _, name := range []string{win.user.Name, "You"} {
		req := api.NameChange{User: win.user.ID, Previous: strings.ToUpper(win.user.Name), Name: name}
		if _, err := laptop.RenameMe(ctx, req); api.CodeOf(err) != api.CodeStale {
			t.Errorf("stale previous spelling with new name %q: %v", name, err)
		}
	}
}
