package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/privatefile"
	"github.com/bonito-labs/drive/internal/server"
)

func TestRelayRemembered(t *testing.T) {
	_, _, start := relayFixture(t)
	path, shutdown := start()
	host := newComputer(t)
	preference := filepath.Join(host.dir(), "relay-restart.json")
	oneRun := host.up(t, "--relay", path)
	if oneRun.Sharing == nil || oneRun.Sharing.RelayRemembered {
		t.Fatal("a single run opted into automatic sharing")
	}
	host.ok(t, "down")
	if host.up(t).Sharing != nil || host.status(t).Sharing.Share {
		t.Fatal("restart enabled sharing without consent")
	}
	host.ok(t, "down")
	up := host.up(t, "--relay", path, "--remember-relay")
	waitRelay(t, host, true)
	if up.Sharing == nil || !up.Sharing.RelayRemembered || !strings.Contains(host.ok(t, "status").out, "Reconnect on server start: yes") {
		t.Fatal("missing restart status")
	}
	if err := privatefile.CheckFile(preference); err != nil {
		t.Fatal(err)
	}
	cfg, err := server.ReadRelay(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(preference)
	if err != nil || strings.Contains(string(data), cfg.Token) {
		t.Fatal("expected a private reference without another copy of the relay token")
	}
	peer := newComputer(t)
	peer.ok(t, "join", linkIn(t, host.ok(t, "invite", "--me").out))
	host.ok(t, "down")
	shutdown()
	out := host.ok(t, "up").out
	if !strings.Contains(out, pendingRelay) || strings.Contains(out, "bonito invite") || !strings.Contains(out, "bonito reach") {
		t.Fatalf("unclear startup while disconnected: %s", out)
	}
	checkRelayOffline(t, host)
	_, shutdown = start()
	defer shutdown()
	waitRelay(t, host, true)
	if got := strings.TrimSpace(peer.ok(t, "cat", "offline.md").out); got != "saved locally" {
		t.Fatal("peer could not use the same address after automatic reconnect")
	}
	host.ok(t, "share", "off")
	if _, err := os.Stat(preference); !os.IsNotExist(err) || host.status(t).Sharing.RelayRemembered {
		t.Fatal("share off did not forget the relay")
	}
	host.ok(t, "down")
	if host.up(t).Sharing != nil || host.status(t).Sharing.Share {
		t.Fatal("drive shared again after share off")
	}
}

func TestHostedRelayRestartReplacement(t *testing.T) {
	_, _, start := relayFixture(t)
	path, shutdown := start()
	defer shutdown()
	cfg, err := server.ReadRelay(path)
	if err != nil {
		t.Fatal(err)
	}
	host := newComputer(t)
	env := Env{Getenv: func(k string) string { return host[k] }, Stdout: io.Discard, Stderr: io.Discard}
	save := func(c server.RelayConfig) {
		t.Helper()
		service := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(c)
		}))
		defer service.Close()
		args := []string{"--service", service.URL, "--signup", "--replace"}
		if err := connectHostedRelay(t.Context(), env, args, service.Client().Transport); err != nil {
			t.Fatal(err)
		}
	}
	save(*cfg)
	host.up(t, "--hosted", "--remember-relay")
	host.ok(t, "down")
	if up := host.up(t); up.Sharing == nil || !up.Sharing.RelayRemembered {
		t.Fatal("hosted preference did not survive restart")
	}
	waitRelay(t, host, true)
	host.ok(t, "down")
	changed := *cfg
	changed.Token += "different"
	save(changed)
	if res := host.up(t); res.Sharing != nil || res.RelayProblem == "" || host.status(t).Sharing.Share {
		t.Fatal("an unapproved change of relay did not fall back to local access with a warning")
	}
	host.ok(t, "down")
	save(*cfg)
	if again := host.up(t); again.Sharing != nil || again.RelayProblem != "" {
		t.Fatal("restoring an earlier file unexpectedly resumed sharing")
	}
	host.ok(t, "down")
	host.up(t, "--hosted", "--remember-relay")
	host.ok(t, "down")
	host.up(t, "--hosted")
	host.ok(t, "down")
	if host.up(t).Sharing != nil {
		t.Fatal("explicit single-run relay retained an older preference")
	}
}

func TestRelayRememberInterruptedSwitch(t *testing.T) {
	_, _, start := relayFixture(t)
	path, shutdown := start()
	defer shutdown()
	host := newComputer(t)
	host.up(t, "--relay", path, "--remember-relay")
	host.ok(t, "down")
	s, err := server.New(server.Config{Data: host.dir()})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a stop between saving LAN mode and clearing the old relay.
	if err := s.Store.SetSetting(t.Context(), "share", "on"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if res := host.up(t); res.RelayProblem == "" || res.Sharing != nil {
		t.Fatal("an interrupted sharing change restored an obsolete relay")
	}
	if state := host.status(t).Sharing; state == nil || !state.Share || state.Relay {
		t.Fatal("expected the most recent LAN setting")
	}
	host.ok(t, "share", "off")
}

func TestRelayRememberRequiresExplicitConfig(t *testing.T) {
	host := newComputer(t)
	for _, command := range []string{"up", "serve"} {
		r := host.run(command, "--remember-relay")
		if r.status != ExitUsage || !strings.Contains(r.errOut, "--remember-relay requires") {
			t.Fatalf("%s: %s", command, r.errOut)
		}
	}
}
