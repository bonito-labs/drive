package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

func TestMountAliasBetweenMoves(t *testing.T) {
	const a, b, c = "https://a.invalid", "https://b.invalid", "https://c.invalid"
	for _, key := range []string{"url", "legacy"} {
		t.Run(key, func(t *testing.T) {
			vars := map[string]string{"BONITO_HOME": t.TempDir(), "HOME": t.TempDir()}
			env := Env{Getenv: func(k string) string { return vars[k] }}
			add := func(name, url string) {
				t.Helper()
				if err := config.Update(env.Getenv, func(cfg *config.Config) error {
					cfg.Set(config.Server{Name: name, URL: url})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			old := dial
			t.Cleanup(func() { dial = old })
			offline := false
			dial = func(config.Server, string) api.Account {
				if offline {
					return &fakeAccount{err: api.Errorf(api.CodeUnavailable, "offline")}
				}
				return &fakeAccount{drives: []api.DriveInfo{{ID: "shared", Name: "Drive"}}}
			}
			add("home", a)
			saved, err := planMount(t.Context(), env, "home/Drive", "")
			if err != nil {
				t.Fatal(err)
			}
			if key == "legacy" {
				saved.state = filepath.Join(filepath.Dir(saved.state), saved.DriveID)
			}
			if err := os.MkdirAll(saved.state, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := saved.save(); err != nil {
				t.Fatal(err)
			}
			resave := func(name string) {
				t.Helper()
				r, err := planMount(t.Context(), env, name+"/Drive", "")
				if err != nil || r.URL != b || r.state != saved.state {
					t.Fatalf("%s lost journal at second address: %s %s %v", name, r.URL, r.state, err)
				}
				if err := r.save(); err != nil {
					t.Fatal(err)
				}
			}
			savedMove(env.Getenv, config.Server{URL: a})(b, "")
			resave("home")
			add("alias", b)
			resave("alias")
			savedMove(env.Getenv, config.Server{URL: b})(c, "")
			for _, name := range []string{"home", "alias"} {
				for _, disconnected := range []bool{true, false} {
					offline = disconnected
					r, err := planMount(t.Context(), env, name+"/Drive", "")
					if err != nil || r.URL != c || r.state != saved.state || !r.validStateKey() {
						t.Errorf("%s offline=%t lost journal after second move: %s %s %v", name, offline, r.URL, r.state, err)
					}
				}
			}
		})
	}
}

func TestSavedMoveTrailingSlash(t *testing.T) {
	vars := map[string]string{"BONITO_HOME": t.TempDir()}
	getenv := func(k string) string { return vars[k] }
	const from, to = "https://a.invalid", "https://b.invalid"
	if err := config.Update(getenv, func(c *config.Config) error {
		c.Set(config.Server{Name: "home", URL: from})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	savedMove(getenv, config.Server{URL: from + "/"})(to, "new-pin")
	c, err := config.Load(getenv)
	if err != nil {
		t.Fatal(err)
	}
	s, _, err := c.Pick("home/Drive")
	if err != nil || s.URL != to || s.Fingerprint != "new-pin" {
		t.Fatalf("move did not update saved server: %s %s %v", s.URL, s.Fingerprint, err)
	}
}
