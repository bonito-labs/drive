package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func managedLogin(t *testing.T, s *Store, issuer, subject, name string, limit int) (string, *Account, api.Me) {
	t.Helper()
	cookie, err := s.SignInManaged(bg, issuer, subject, name, "Browser", limit)
	check(t, err)
	a, err := s.SessionAccount(cookie, "")
	check(t, err)
	me, err := a.Me(bg)
	check(t, err)
	if me.User.Admin || me.Token.Kind != api.DeviceToken || me.Token.Label != "Browser" {
		t.Fatalf("unexpected managed browser: %+v", me)
	}
	return cookie, a, me
}

func TestManagedPrivateDrives(t *testing.T) {
	s, boss, _ := timed(t)
	type person struct {
		issuer, subject, drive string
		me                     api.Me
	}
	// The providers may use the same subject. Subjects are case sensitive.
	people := []person{
		{issuer: "https://one.example", subject: "Ada"},
		{issuer: "https://two.example", subject: "Ada"},
		{issuer: "https://one.example", subject: "ada"},
	}
	for i := range people {
		p := &people[i]
		_, a, me := managedLogin(t, s, p.issuer, p.subject, "Boss", len(people))
		p.me = me
		if me.User.Name == "Boss" {
			t.Fatal("reused the local owner's name")
		}
		d, err := a.Open(bg, "Drive")
		check(t, err)
		info, err := d.Info(bg)
		check(t, err)
		p.drive = info.ID
		save(t, d, "plan.txt", 0, text(p.me.User.Name))
		_, err = a.CreateToken(bg, api.TokenRequest{
			Kind: api.AgentToken, Label: p.me.User.Name, Grants: []api.Grant{{Drive: p.drive}},
		})
		check(t, err)
	}
	for _, p := range people {
		_, a, me := managedLogin(t, s, p.issuer, p.subject, "Changed name", 0)
		if me.User != p.me.User || me.Token.ID == p.me.Token.ID {
			t.Fatalf("return visit changed the user or reused a device: %+v", me)
		}
		drives, err := a.Drives(bg)
		check(t, err)
		if len(drives) != 1 || drives[0].ID != p.drive || drives[0].Name != "Drive" || drives[0].Role != api.Owner {
			t.Fatalf("wrong drives: %+v", drives)
		}
		d, err := a.Open(bg, "Drive")
		check(t, err)
		if got := textOf(t, d, "plan.txt"); got != p.me.User.Name {
			t.Fatalf("wrong plan for %s: %s", p.me.User.Name, got)
		}
		members, err := a.Members(bg, p.drive)
		check(t, err)
		if len(members) != 1 || members[0].User != me.User {
			t.Fatalf("wrong members: %+v", members)
		}
		tokens, err := a.Tokens(bg)
		check(t, err)
		if len(tokens) != 3 {
			t.Fatalf("expected two browsers and one agent, got %+v", tokens)
		}
		for _, token := range tokens {
			if token.Kind == api.AgentToken && (token.Label != me.User.Name || len(token.Grants) != 1 || token.Grants[0].Drive != p.drive) {
				t.Fatalf("another account's token: %+v", token)
			}
		}
		if _, err := a.Users(bg); api.CodeOf(err) != api.CodeForbidden {
			t.Fatalf("listed server users: %v", err)
		}
		if _, err := boss.Open(bg, p.drive); api.CodeOf(err) != api.CodeNotFound {
			t.Fatalf("owner of server was given a private drive: %v", err)
		}
		for _, other := range people {
			if p.issuer == other.issuer && p.subject == other.subject {
				continue
			}
			if other.me.User.Name == me.User.Name || other.me.User.ID == me.User.ID || other.drive == p.drive {
				t.Fatal("merged unrelated identities")
			}
			if _, err := a.Open(bg, other.drive); api.CodeOf(err) != api.CodeNotFound {
				t.Fatalf("opened another account's drive: %v", err)
			}
			if _, err := a.CreateToken(bg, api.TokenRequest{Kind: api.AgentToken, Label: "Reader", Grants: []api.Grant{{Drive: other.drive}}}); api.CodeOf(err) != api.CodeNotFound {
				t.Fatalf("granted another account's drive: %v", err)
			}
		}
	}
}

func TestManagedConcurrentSignIn(t *testing.T) {
	for _, same := range []bool{true, false} {
		t.Run(fmt.Sprintf("same identity %t", same), func(t *testing.T) {
			bucket := newBucket()
			s, _ := joins(t, bucket)
			_, err := s.Setup(bg, "Boss", "Laptop")
			check(t, err)
			other, _ := joins(t, bucket)
			servers := []*Store{s, other}
			type result struct {
				cookie string
				err    error
			}
			const n = 12
			start := make(chan struct{})
			done := make(chan result, n)
			for i := range n {
				go func() {
					sub := "subject"
					if !same {
						sub = fmt.Sprint(i)
					}
					<-start
					on := servers[i%len(servers)]
					cookie, err := on.SignInManaged(bg, "https://id.example", sub, "Ada", "Browser", 1)
					done <- result{cookie, err}
				}()
			}
			close(start)
			cookies := map[string]bool{}
			for range n {
				r := <-done
				if r.err != nil {
					if same || api.CodeOf(r.err) != api.CodeFull || r.cookie != "" {
						t.Errorf("unexpected sign-in refusal: %v", r.err)
					}
					continue
				}
				cookies[r.cookie] = true
			}
			equalAll(t, servers...)
			for cookie := range cookies {
				for _, on := range servers {
					_, err := on.SessionAccount(cookie, "")
					check(t, err)
				}
			}
			want := 1
			if same {
				want = n
			}
			if len(cookies) != want || count(t, s, "sessions") != want || count(t, s, "users") != 2 || count(t, s, "drives") != 1 {
				t.Fatalf("%d distinct sessions, expected %d on a single managed account", len(cookies), want)
			}
		})
	}
}

func TestManagedRegistration(t *testing.T) {
	s := fresh(t)
	const issuer = "https://id.example"
	if _, err := s.SignInManaged(bg, issuer, "abc", "Name", "Browser", 1); api.CodeOf(err) != api.CodeForbidden {
		t.Fatal("registered on an empty server:", err)
	}
	_, err := s.SetupWithBrowser(bg, "Admin", "Server")
	check(t, err)
	for _, tc := range []struct {
		issuer, sub, label string
		limit              int
		code               api.Code
	}{
		{"", "abc", "Browser", 1, api.CodeInvalid},
		{issuer, "", "Browser", 1, api.CodeInvalid},
		{issuer, "a\x00bc", "Browser", 1, api.CodeInvalid},
		{issuer, "abc", "Browser", -1, api.CodeInvalid},
		{issuer, "abc", "Browser", 0, api.CodeForbidden},
		{issuer, "abc", "", 1, api.CodeInvalid}, // failure after making a drive must roll back
	} {
		if cookie, err := s.SignInManaged(bg, tc.issuer, tc.sub, "Name", tc.label, tc.limit); cookie != "" || api.CodeOf(err) != tc.code {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	if count(t, s, "users") != 1 || count(t, s, "drives") != 0 || count(t, s, "tokens") != 1 {
		t.Fatal("refused sign-ins left accounts, drives or tokens")
	}
	for i, name := range []string{"", "You", "Someone", "u\nser", strings.Repeat("界", 100), strings.Repeat("界", 100)} {
		_, _, me := managedLogin(t, s, issuer, fmt.Sprint(i), name, i+1)
		if _, err := cleanLabel("A person", me.User.Name); err != nil || me.User.Name == "You" || me.User.Name == "Someone" {
			t.Errorf("bad name %q", me.User.Name)
		}
	}
	if pending, err := s.BrowserSetupPending(bg); err != nil || !pending {
		t.Fatal("managed registration consumed the server owner's claim:", err)
	}
}

func TestManagedRevokeAndRemove(t *testing.T) {
	s, owner, _ := timed(t)
	const issuer = "https://id.example"
	first, a, m := managedLogin(t, s, issuer, "person", "Ada", 1)
	second, b, _ := managedLogin(t, s, issuer, "person", "Ada", 0)
	_, err := b.RevokeToken(bg, m.Token.ID)
	check(t, err)
	if _, err := s.SessionAccount(first, ""); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatal("revoked browser still works:", err)
	}
	if _, err := a.Drives(bg); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatal("old account handle still works:", err)
	}
	d, err := b.Open(bg, "Drive")
	check(t, err)
	info, err := d.Info(bg)
	check(t, err)
	check(t, owner.RemoveUser(bg, m.User.ID))
	if _, err := s.SessionAccount(second, ""); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatal("removed account still signed in:", err)
	}
	if _, err := owner.Open(bg, info.ID); err != nil {
		t.Fatal("administrator did not take over the orphaned drive:", err)
	}
	_, err = s.AddUser(bg, api.User{ID: m.User.ID, Name: "New local account"})
	check(t, err)
	if _, err := s.SignInManaged(bg, issuer, "person", "Ada", "Browser", 1); api.CodeOf(err) != api.CodeForbidden {
		t.Fatal("removed identity could return:", err)
	}
	managedLogin(t, s, issuer, "someone-else", "Ada", 1)
}

func TestManagedRestore(t *testing.T) {
	s, owner, _ := timed(t)
	const issuer = "https://id.example"
	cookie, a, before := managedLogin(t, s, issuer, "id", "Ada", 1)
	d, err := a.Open(bg, "Drive")
	check(t, err)
	info, err := d.Info(bg)
	check(t, err)
	save(t, d, "plan.txt", 0, text("keep"))
	check(t, a.RenameDrive(bg, info.ID, "Project"))
	check(t, s.EndSession(bg, cookie))
	recovered := restored(t, s, owner, t.TempDir()).s
	_, again, after := managedLogin(t, recovered, issuer, "id", "New name", 0)
	project, err := again.Open(bg, "Project")
	check(t, err)
	got, err := project.Info(bg)
	check(t, err)
	if before.User != after.User || info.ID != got.ID || textOf(t, project, "plan.txt") != "keep" || count(t, recovered, "drives") != 1 {
		t.Fatal("a return visit after restore did not recover the same user, drive and file")
	}
	check(t, again.DeleteDrive(bg, got.ID))
	_, again, _ = managedLogin(t, recovered, issuer, "id", "Ada", 0)
	if drives, err := again.Drives(bg); err != nil || len(drives) > 0 {
		t.Fatal("sign-in brought a deleted drive back:", drives, err)
	}
}
