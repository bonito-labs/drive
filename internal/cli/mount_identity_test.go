package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

func TestMountServerIdentity(t *testing.T) {
	old := dial
	t.Cleanup(func() { dial = old })
	const home = "https://home.invalid"
	for _, tc := range []struct {
		name, server, url string
	}{
		{"reused name", "home", "https://other.invalid"},
		{"alias", "alias", home},
		{"old alias key", "alias", home},
		{"verified move", "home", "https://new.invalid"},
		{"token trailing slash", "", home + "/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vars := map[string]string{"BONITO_HOME": t.TempDir(), "HOME": t.TempDir()}
			env := Env{Getenv: func(k string) string { return vars[k] }}
			configure := func(name, url string) string {
				t.Helper()
				if name == "" {
					vars["BONITO_URL"], vars["BONITO_TOKEN"] = url, "test-token"
					return "Drive"
				}
				if err := config.Update(env.Getenv, func(c *config.Config) error {
					c.Set(config.Server{Name: name, URL: url})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				return name + "/Drive"
			}
			offline := false
			dial = func(config.Server, string) api.Account {
				if offline {
					return &fakeAccount{err: api.Errorf(api.CodeUnavailable, "offline")}
				}
				return &fakeAccount{drives: []api.DriveInfo{{ID: "shared", Name: "Drive"}}}
			}
			first := "home"
			if tc.server == "" {
				first = ""
			}
			original := configure(first, home)
			saved, err := planMount(t.Context(), env, original, "")
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "old alias key" {
				saved.state = filepath.Join(filepath.Dir(saved.state), saved.keyFor(first))
			}
			if err := os.MkdirAll(saved.state, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := saved.save(); err != nil {
				t.Fatal(err)
			}
			target := original
			if tc.name == "verified move" {
				const interim = "https://interim.invalid"
				savedMove(env.Getenv, config.Server{URL: home})(interim, "")
				savedMove(env.Getenv, config.Server{URL: interim})(tc.url, "")
			} else {
				target = configure(tc.server, tc.url)
			}
			offline = true
			got, err := planMount(t.Context(), env, target, "")
			if tc.name == "reused name" {
				if _, err := connectMount(env, saved)(t.Context()); api.CodeOf(err) != api.CodeUnauthorized {
					t.Errorf("reconnect should refuse a reassigned server name: %v", err)
				}
				if api.CodeOf(err) != api.CodeUnavailable {
					t.Errorf("offline mount reused another server's record: %s, %v", got.state, err)
				}
				offline = false
				got, err = planMount(t.Context(), env, target, "")
				if err != nil {
					t.Fatal(err)
				}
				if got.state == saved.state {
					t.Fatal("a different server reused the original journal")
				}
				return
			}
			if err != nil || got.state != saved.state {
				t.Errorf("offline mount lost the journal: %s, %v", got.state, err)
			}
			offline = false
			got, err = planMount(t.Context(), env, target, "")
			if err != nil || got.state != saved.state {
				t.Fatalf("online mount lost the journal: %s, %v", got.state, err)
			}
			if err := got.save(); err != nil {
				t.Fatal(err)
			}
			record, err := readMount(saved.state)
			if err != nil || !record.validStateKey() {
				t.Fatalf("resaving invalidated the journal key: %v", err)
			}
			offline = true
			if tc.server == "" {
				vars["BONITO_URL"] = home
			}
			if again, err := planMount(t.Context(), env, original, ""); err != nil || again.state != saved.state {
				t.Fatalf("original address lost the journal after resave: %s, %v", again.state, err)
			}
		})
	}
}
