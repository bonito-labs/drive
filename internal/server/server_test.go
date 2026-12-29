package server

import (
	"cmp"
	"net/http/httptest"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/client"
)

func start(t *testing.T) (*Server, string) {
	t.Helper()
	s, err := New(Config{Data: t.TempDir(), Name: "test"})
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(s)
	t.Cleanup(func() {
		s.Close()
		web.Close()
	})
	return s, web.URL
}

// TestConformance runs the whole suite through the real client, HTTP and a store on disk.
func TestConformance(t *testing.T) {
	t.Parallel()
	apitest.Run(t, apitest.GrantByID, whole)
}

func TestReadBlocks(t *testing.T) { apitest.RunReadBlocks(t, whole) }

func whole(t *testing.T) apitest.Open {
	s, url := start(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	owner, err := s.Store.Setup(t.Context(), "Boss", "setup")
	must(err)
	boss := client.New(client.Config{URL: url, Token: owner.Secret})
	drive, err := boss.CreateDrive(t.Context(), "test")
	must(err)
	known := map[string]bool{}
	return func(t *testing.T, g apitest.Grant) api.Drive {
		if !known[g.Actor.User] {
			known[g.Actor.User] = true
			_, err := s.Store.AddUser(t.Context(), api.User{ID: g.Actor.User, Name: g.Actor.Name})
			must(err)
			role := api.Editor
			if g.Owner {
				role = api.Owner
			}
			must(boss.SetMember(t.Context(), drive.ID, g.Actor.User, role))
		}
		req := api.TokenRequest{Label: g.Actor.Label, Kind: g.Actor.Kind}
		if g.Prefix != "" || g.ReadOnly {
			req.Grants = []api.Grant{{Drive: drive.ID, Folder: g.Prefix, Write: !g.ReadOnly}}
		}
		if req.Kind == "" {
			req.Kind = api.DeviceToken
		}
		if req.Label == "" {
			req.Label = g.Actor.Name
		}
		token, err := s.Store.Issue(t.Context(), g.Actor.User, req)
		must(err)
		d, err := client.New(client.Config{URL: url, Token: token.Secret, Session: g.Actor.Session}).Open(t.Context(), drive.ID)
		must(err)
		return d
	}
}

func TestDrafts(t *testing.T) {
	t.Parallel()
	apitest.RunDrafts(t, func(t *testing.T) (string, apitest.SignIn) {
		s, url := start(t)
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		owner, err := s.Store.Setup(t.Context(), "Boss", "setup")
		must(err)
		boss := client.New(client.Config{URL: url, Token: owner.Secret})
		drive, err := boss.CreateDrive(t.Context(), "test")
		must(err)
		known := map[string]bool{}
		return drive.ID, func(t *testing.T, who api.Actor, role api.Role, grants ...api.Grant) api.Account {
			if !known[who.User] {
				known[who.User] = true
				_, err := s.Store.AddUser(t.Context(), api.User{ID: who.User, Name: who.Name})
				must(err)
				if role != "" {
					must(boss.SetMember(t.Context(), drive.ID, who.User, role))
				}
			}
			token, err := s.Store.Issue(t.Context(), who.User, api.TokenRequest{
				Label: cmp.Or(who.Label, who.Name), Kind: cmp.Or(who.Kind, api.DeviceToken), Grants: grants,
			})
			must(err)
			return client.New(client.Config{URL: url, Token: token.Secret, Session: who.Session})
		}
	})
}
