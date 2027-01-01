package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func env(pairs ...string) func(string) string {
	m := map[string]string{}
	for i := 0; i < len(pairs); i += 2 {
		m[pairs[i]] = pairs[i+1]
	}
	return func(k string) string { return m[k] }
}

func save(t *testing.T, dir string, def string, servers ...Server) {
	t.Helper()
	err := Update(env("BONITO_HOME", dir), func(c *Config) error {
		c.Default = def
		for _, s := range servers {
			c.Set(s)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMissingFileIsEmpty(t *testing.T) {
	c, err := Load(env("BONITO_HOME", t.TempDir()))
	if err != nil || len(c.Servers) != 0 {
		t.Fatalf("got %+v, %v", c, err)
	}
	if _, _, err := c.Pick(""); !errors.Is(err, ErrNoServer) {
		t.Fatalf("got %v", err)
	}
}

func TestFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses HOME")
	}
	home := t.TempDir()
	want := filepath.Join(home, ".config", "bonito")
	if runtime.GOOS == "darwin" {
		want = filepath.Join(home, "Library", "Application Support", "bonito")
	}
	c, err := Load(env("HOME", home))
	if err != nil || c.Dir() != want {
		t.Fatalf("got %v %v, want %s", c, err, want)
	}
	if _, err := Load(env()); err == nil || !strings.Contains(err.Error(), "BONITO_HOME") {
		t.Fatalf("got %v", err)
	}
	if _, err := Load(env("BONITO_URL", "u", "BONITO_TOKEN", "t")); err != nil {
		t.Fatalf("environment alone: %v", err)
	}
}

func TestPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no unix permissions")
	}
	dir := filepath.Join(t.TempDir(), "bonito")
	check := func() {
		t.Helper()
		for path, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, fileName): 0o600} {
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != want {
				t.Fatalf("%s: %v %v, want %v", path, info.Mode(), err, want)
			}
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 2 { // the config and heldFile
			t.Fatalf("left behind: %v", entries)
		}
	}
	save(t, dir, "", Server{Name: "a"})
	check()
	os.Chmod(dir, 0o755)
	os.Chmod(filepath.Join(dir, fileName), 0o644)
	c, err := Load(env("BONITO_HOME", dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestDamagedFileIsKept(t *testing.T) {
	for _, data := range []string{"{not json", "null\n"} {
		t.Run(data, func(t *testing.T) { testDamagedFileIsKept(t, data) })
	}
}

func testDamagedFileIsKept(t *testing.T, damaged string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, fileName)
	save(t, dir, "", Server{Name: "a"})
	loaded, err := Load(env("BONITO_HOME", dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(damaged), 0o600); err != nil {
		t.Fatal(err)
	}
	_, loadErr := Load(env("BONITO_HOME", dir))
	updateErr := Update(env("BONITO_HOME", dir), func(*Config) error { t.Error("changed a damaged config"); return nil })
	for _, err := range []error{loadErr, updateErr, loaded.Save()} {
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "move it") {
			t.Errorf("got %v", err)
		}
	}
	if data, _ := os.ReadFile(path); string(data) != damaged {
		t.Errorf("file is now %q", data)
	}
}

func TestConcurrentUpdate(t *testing.T) {
	getenv := env("BONITO_HOME", t.TempDir())
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			err := Update(getenv, func(c *Config) error {
				time.Sleep(time.Millisecond)
				c.Set(Server{Name: fmt.Sprint(i)})
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	c, err := Load(getenv)
	if err != nil || len(c.Servers) != 20 {
		t.Fatalf("got %d servers, %v", len(c.Servers), err)
	}
}

func TestLocks(t *testing.T) {
	dir := t.TempDir()
	getenv := env("BONITO_HOME", dir)
	path := filepath.Join(dir, "config.lock")
	noop := func(*Config) error { return nil }
	if err := os.WriteFile(path, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Only the held lock needs a short timeout. Recovering both stale
	// files takes several attempts, even when no other process is running.
	wait := lockWait
	lockWait = 50 * time.Millisecond
	err := Update(getenv, noop)
	lockWait = wait
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("held lock: %v", err)
	}
	old := time.Now().Add(-time.Hour)
	locks := []string{path, path + ".break"}
	for _, p := range locks {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := Update(getenv, noop); err != nil {
		t.Fatalf("stale lock: %v", err)
	}
	for _, p := range locks {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected %s to be gone, got %v", p, err)
		}
	}
}

// A process that is killed while it saves holds nobody up, and one that only
// takes long keeps its lock.
func TestLockOfAKilledProcess(t *testing.T) {
	if dir := os.Getenv("BONITO_TEST_HOLD"); dir != "" {
		unlock, err := lock(filepath.Join(dir, "config.lock"))
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		os.Stdout.WriteString("held\n")
		time.Sleep(time.Minute)
		return
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "config.lock")
	getenv, noop := env("BONITO_HOME", dir), func(*Config) error { return nil }
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockOfAKilledProcess$")
	cmd.Env = append(os.Environ(), "BONITO_TEST_HOLD="+dir)
	out, err := cmd.StdoutPipe()
	if err := errors.Join(err, cmd.Start()); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	if _, err := io.ReadFull(out, make([]byte, len("held\n"))); err != nil {
		t.Fatal(err)
	}

	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	wait := lockWait
	defer func() { lockWait = wait }()
	lockWait = 200 * time.Millisecond
	if err := Update(getenv, noop); err == nil {
		t.Fatal("it took the lock of a process that still runs")
	}

	lockWait = 5 * time.Second
	if now := time.Now(); os.Chtimes(path, now, now) != nil {
		t.Fatal("the lock is gone")
	}
	cmd.Process.Kill()
	cmd.Wait()
	if err := Update(getenv, noop); err != nil {
		t.Fatal(err)
	}
}

func TestPick(t *testing.T) {
	a := Server{Name: "a", URL: "https://a", Token: "ta", Drive: "docs"}
	b := Server{Name: "b", URL: "https://b", Token: "tb", Fingerprint: "fp"}
	tests := []struct {
		name          string
		servers       []Server
		def           string
		env           []string
		ask           string
		server, drive string
		token, errHas string
	}{
		{name: "only server", servers: []Server{a}, server: "a", drive: "docs", token: "ta"},
		{name: "only server, no drive", servers: []Server{b}, server: "b", token: "tb"},
		{name: "drive name", servers: []Server{a}, ask: "x", server: "a", drive: "x", token: "ta"},
		{name: "server and drive", servers: []Server{a, b}, ask: "b/x", server: "b", drive: "x", token: "tb"},
		{name: "server alone", servers: []Server{a, b}, ask: "a/", server: "a", drive: "docs", token: "ta"},
		{name: "default", servers: []Server{a, b}, def: "b/notes", server: "b", drive: "notes", token: "tb"},
		{name: "default server for a drive", servers: []Server{a, b}, def: "b/notes", ask: "x", server: "b", drive: "x", token: "tb"},
		{name: "default without server", servers: []Server{a, b}, def: "docs", server: "a", drive: "docs", token: "ta"},
		{name: "stale default", servers: []Server{a}, def: "gone/x", server: "a", drive: "docs", token: "ta"},
		{name: "cannot decide", servers: []Server{a, b}, errHas: "a (drive docs), b. Add --server a"},
		{name: "unknown server", servers: []Server{a}, ask: "z/", errHas: "You have: a"},
		{name: "draft on unknown server with a default", servers: []Server{a, b}, def: "a/docs", ask: "z/docs/x", errHas: "There is no server called z."},
		{name: "unknown server or a draft", servers: []Server{a, b}, ask: "z/x", errHas: "There is no server called z. You have: a (drive docs), b. If that is a drive, put its server in front: a/z/x."},
		{name: "draft", servers: []Server{a}, ask: "docs/my draft", server: "a", drive: "docs/my draft", token: "ta"},
		{name: "draft on a server", servers: []Server{a, b}, ask: "b/docs/x", server: "b", drive: "docs/x", token: "tb"},
		{name: "draft on the default server", servers: []Server{a, b}, def: "b/notes", ask: "docs/x", server: "b", drive: "docs/x", token: "tb"},
		{name: "draft of the drive of a server", servers: []Server{a, b}, ask: "docs/x", server: "a", drive: "docs/x", token: "ta"},
		{name: "draft as the default", servers: []Server{a, b}, def: "b/docs/x", server: "b", drive: "docs/x", token: "tb"},
		{name: "draft in the environment", servers: []Server{a}, env: []string{"BONITO_URL", "https://e", "BONITO_TOKEN", "te", "BONITO_DRIVE", "docs/x"}, drive: "docs/x", token: "te"},
		{name: "BONITO_DRIVE", servers: []Server{a, b}, def: "a/docs", env: []string{"BONITO_DRIVE", "b/env"}, server: "b", drive: "env", token: "tb"},
		{name: "name beats BONITO_DRIVE", servers: []Server{a}, env: []string{"BONITO_DRIVE", "env"}, ask: "x", server: "a", drive: "x", token: "ta"},
		{name: "environment server", servers: []Server{a}, def: "a/docs", env: []string{"BONITO_URL", "https://e", "BONITO_TOKEN", "te"}, token: "te"},
		{name: "environment with nothing saved", env: []string{"BONITO_URL", "https://e", "BONITO_TOKEN", "te", "BONITO_DRIVE", "d"}, drive: "d", token: "te"},
		{name: "environment refuses saved server", servers: []Server{a}, env: []string{"BONITO_URL", "https://e", "BONITO_TOKEN", "te"}, ask: "a/docs", errHas: "Unset BONITO_URL"},
		{name: "saved URL", servers: []Server{a, b}, env: []string{"BONITO_URL", "https://b/"}, server: "b", token: "tb"},
		{name: "URL alone", servers: []Server{a}, env: []string{"BONITO_URL", "https://e"}, errHas: "without BONITO_TOKEN"},
		{name: "token alone", servers: []Server{a}, env: []string{"BONITO_TOKEN", "te"}, errHas: "without BONITO_URL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			save(t, dir, tt.def, tt.servers...)
			c, err := Load(env(append(tt.env, "BONITO_HOME", dir)...))
			var s Server
			var drive string
			if err == nil {
				s, drive, err = c.Pick(tt.ask)
			}
			if tt.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), tt.errHas) {
					t.Fatalf("got %v, want %q", err, tt.errHas)
				}
				return
			}
			if err != nil || s.Name != tt.server || drive != tt.drive || s.Token != tt.token {
				t.Fatalf("got %+v %q %v", s, drive, err)
			}
		})
	}
}

func TestEnvironmentIsNotSaved(t *testing.T) {
	dir := t.TempDir()
	save(t, dir, "", Server{Name: "a", URL: "https://a", Fingerprint: "fp"})
	c, err := Load(env("BONITO_HOME", dir, "BONITO_URL", "https://a", "BONITO_TOKEN", "secret"))
	if err != nil {
		t.Fatal(err)
	}
	if s, _, _ := c.Pick(""); s.Fingerprint != "fp" {
		t.Errorf("fingerprint of the saved address lost: %+v", s)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, fileName)); strings.Contains(string(data), "secret") {
		t.Errorf("saved the environment token: %s", data)
	}
}

func TestSetAndRemove(t *testing.T) {
	c := &Config{Default: "a/x"}
	c.Set(Server{Name: "a", Token: "1"})
	c.Set(Server{Name: "a", Token: "2"})
	if len(c.Servers) != 1 || c.Servers[0].Token != "2" {
		t.Fatalf("got %+v", c.Servers)
	}
	if !c.Remove("a") || c.Remove("a") || c.Default != "" || len(c.Servers) != 0 {
		t.Fatalf("got %+v", c)
	}
}
