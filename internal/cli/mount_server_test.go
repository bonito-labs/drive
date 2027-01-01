package cli

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

func TestMountWarningsSeparateServers(t *testing.T) {
	vars := map[string]string{"BONITO_HOME": t.TempDir(), "HOME": t.TempDir()}
	env := Env{Getenv: func(k string) string { return vars[k] }}
	if err := config.Update(env.Getenv, func(c *config.Config) error {
		c.Set(config.Server{Name: "home", URL: "https://home.invalid"})
		c.Set(config.Server{Name: "work", URL: "https://work.invalid"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	old := dial
	t.Cleanup(func() { dial = old })
	dial = func(config.Server, string) api.Account {
		return &fakeAccount{drives: []api.DriveInfo{{ID: "shared", Name: "Drive"}}}
	}
	plan := func(server string) mountRecord {
		t.Helper()
		r, err := planMount(t.Context(), env, server+"/Drive", "")
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	save := func(r mountRecord, id string) {
		t.Helper()
		files := filepath.Join(r.state, "files")
		if err := os.MkdirAll(files, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := r.save(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(files, "check-save-"+id), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	home, work := plan("home"), plan("work")
	if home.state == work.state {
		t.Errorf("both servers planned the same state directory %s", home.state)
	}
	// An existing installation can have a warning under the old drive-only key.
	home.state = filepath.Join(vars["BONITO_HOME"], mountsFolder, home.DriveID)
	save(home, "aaaaaaaaaaaa")
	work = plan("work")
	if work.state == home.state || work.Folder == home.Folder {
		t.Fatalf("work reused home's state or folder: %s, %s", work.state, work.Folder)
	}
	save(work, "bbbbbbbbbbbb")
	if !home.validStateKey() || !work.validStateKey() {
		t.Fatal("review must accept both legacy and server-specific keys")
	}
	wrong := work
	wrong.Server, wrong.URL = home.Server, home.URL
	if wrong.validStateKey() {
		t.Fatal("work's state key accepted a record from home")
	}
	dial = func(config.Server, string) api.Account {
		return &fakeAccount{err: api.Errorf(api.CodeUnavailable, "offline")}
	}
	if plan("home").state != home.state || plan("work").state != work.state {
		t.Fatal("offline remount lost the saved state")
	}
	if runtime.GOOS == "darwin" {
		if err := reviewMount(io.Discard, vars["BONITO_HOME"], "bbbbbbbbbbbb", false); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(work.state, "files", "reviewed-save-bbbbbbbbbbbb")); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(home.state, "files", "check-save-aaaaaaaaaaaa")); err != nil {
			t.Fatal(err)
		}
	}
}
