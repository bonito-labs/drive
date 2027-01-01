package cli

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/server"
)

func TestRelayLegacyStatus(t *testing.T) {
	for _, tt := range []struct {
		field string
		want  bool
	}{
		{"", true},
		{`,"relay_connected":false`, false},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"share":true,"relay":true,"fingerprint":"pin","url":"https://relay.example.com"`+tt.field+"}")
		}))
		state, err := serverShare(t.Context(), config.Server{URL: s.URL}, nil)
		s.Close()
		if err != nil || state.RelayConnected != tt.want || state.relayPending() == tt.want {
			t.Fatalf("relay status with %q: %+v, %v", tt.field, state, err)
		}
	}
}

func TestRelayFailedFirstBind(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	dir := filepath.Join(t.TempDir(), "relay")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	control := "127.0.0.1:7422"
	if busy.Addr().String() == control {
		control = "127.0.0.1:7423"
	}
	err = server.RunRelay(ctx, dir, busy.Addr().String(), control, func(string) {
		t.Fatal("started with a busy port")
	})
	if _, ok := err.(*net.OpError); !ok {
		t.Fatalf("expected bind error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "relay.json")); !os.IsNotExist(err) {
		t.Fatalf("failed startup committed relay addresses: %v", err)
	}
}

func relayFixture(t *testing.T) (public, control string, start func() (string, func())) {
	t.Helper()
	reserve := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	a, b := reserve(), reserve()
	public, control = a.Addr().String(), b.Addr().String()
	a.Close()
	b.Close()
	dir := filepath.Join(t.TempDir(), "relay")
	start = func() (string, func()) {
		ctx, stop := context.WithCancel(t.Context())
		t.Cleanup(stop)
		files := make(chan string, 1)
		done := make(chan error, 1)
		go func() { done <- server.RunRelay(ctx, dir, public, control, func(path string) { files <- path }) }()
		var path string
		select {
		case path = <-files:
		case err := <-done:
			t.Fatal(err)
		case <-time.After(10 * time.Second):
			t.Fatal("relay did not start")
		}
		return path, func() {
			stop()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
	}
	return public, control, start
}

func waitRelay(t *testing.T, host computer, connected bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		report := host.status(t)
		s := report.Sharing
		if s == nil || !s.Share || !s.Relay {
			t.Fatalf("relay sharing not enabled: %+v", s)
		}
		if s.RelayConnected == connected {
			if !connected && (s.URL != report.URL || s.Fingerprint != "") {
				t.Fatalf("disconnected relay advertising a public address: %+v", s)
			}
			if connected && (s.URL == report.URL || s.Fingerprint == "") {
				t.Fatalf("connected relay missing its pinned address: %+v", s)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for relay connected=%t, got %+v", connected, s)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func checkRelayOffline(t *testing.T, host computer) {
	t.Helper()
	waitRelay(t, host, false)
	for _, cmd := range []string{"reach", "status"} {
		out := host.ok(t, cmd).out
		if !strings.Contains(out, "relay: disconnected") || strings.Contains(out, "bonito invite") || strings.Contains(out, "bonito share on") {
			t.Fatalf("%s while disconnected: %s", cmd, out)
		}
	}
	for _, args := range [][]string{{"invite", "--me"}, {"invite", "--yes"}} {
		r := host.run(args...)
		if r.status == 0 || r.out != "" || !strings.Contains(r.errOut, "relay is disconnected") || strings.Contains(r.errOut, "local network") {
			t.Fatalf("%v while disconnected: %+v", args, r)
		}
	}
	if out := host.ok(t, "open", "--print").out; !strings.HasPrefix(out, host.saved(t).URL+"/signin#") {
		t.Fatal("local browser sign-in unavailable during the outage")
	}
	if r := bonito(host, "saved locally", "put", "-", "offline.md"); r.status != 0 {
		t.Fatal(r.errOut)
	}
	if got := host.ok(t, "cat", "offline.md").out; strings.TrimSpace(got) != "saved locally" {
		t.Fatal(got)
	}
}

func TestRelayOfflineStartup(t *testing.T) {
	_, control, start := relayFixture(t)
	path, shutdown := start()
	shutdown()
	// Let the TCP dial succeed but stall TLS. Local startup must not wait
	// for a network timeout, and share off must cancel the outstanding dial.
	stalled, err := net.Listen("tcp", control)
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()
	host := newComputer(t)
	began := time.Now()
	host.up(t, "--relay", path)
	if elapsed := time.Since(began); elapsed > 8*time.Second {
		t.Fatalf("local startup waited %s for the relay", elapsed)
	}
	checkRelayOffline(t, host)
	stalled.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second))
	conn, err := stalled.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	host.ok(t, "share", "off")
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.Copy(io.Discard, conn); os.IsTimeout(err) {
		t.Fatal("share off did not cancel the pending registration")
	}
	stalled.Close()
	if s := host.status(t).Sharing; s == nil || s.Share || s.RelayConnected {
		t.Fatalf("still sharing after cancellation: %+v", s)
	}
	if out := host.ok(t, "share", "on").out; !strings.Contains(out, "relay: disconnected") {
		t.Fatalf("missing offline status: %s", out)
	}
	_, shutdown = start()
	defer shutdown()
	waitRelay(t, host, true)
	peer := newComputer(t)
	peer.ok(t, "join", linkIn(t, host.ok(t, "invite", "--me").out))
	if got := peer.ok(t, "cat", "offline.md").out; strings.TrimSpace(got) != "saved locally" {
		t.Fatal(got)
	}
}

func TestRelayJoin(t *testing.T) {
	public, _, start := relayFixture(t)
	path, shutdown := start()
	host := newComputer(t)
	host.up(t, "--relay", path)
	if r := host.run("cloud", "provision", "Nope"); r.status == 0 || !strings.Contains(r.errOut, "public HTTPS") {
		t.Fatal("expected relay provisioning to fail", r.errOut)
	}
	if strings.Contains(host.ok(t, "drive", "list").out, "Nope") {
		t.Fatal("created a drive on a relay host")
	}
	if !strings.Contains(host.ok(t, "reach").out, "Bonito relay: https://"+public) {
		t.Fatal("missing relay address")
	}
	raw := linkIn(t, host.ok(t, "invite", "--me").out)
	link, err := client.ParseLink(raw)
	if err != nil || link.URL != "https://"+public || link.Fingerprint == "" {
		t.Fatalf("missing pinned relay address: %v", err)
	}
	peer := newComputer(t)
	peer.ok(t, "join", raw)
	if peer.saved(t).Fingerprint != link.Fingerprint {
		t.Fatal("join lost the drive pin")
	}
	shutdown()
	checkRelayOffline(t, host)
	_, shutdown = start()
	defer shutdown()
	waitRelay(t, host, true)
	if got := peer.ok(t, "cat", "offline.md").out; strings.TrimSpace(got) != "saved locally" {
		t.Fatal(got)
	}
	if r := bonito(peer, "from remote", "put", "-", "handoff.md"); r.status != 0 {
		t.Fatal(r.errOut)
	}
	if got := host.ok(t, "cat", "handoff.md").out; strings.TrimSpace(got) != "from remote" {
		t.Fatal(got)
	}
	host.ok(t, "share", "off")
	if host.status(t).Sharing.Share {
		t.Fatal("still sharing")
	}
	host.ok(t, "down")
	host.up(t)
	if host.status(t).Sharing.Share {
		t.Fatal("restart exposed the drive")
	}
	host.ok(t, "down")
	cfg, err := server.ReadRelay(path)
	if err != nil {
		t.Fatal(err)
	}
	service := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(cfg)
	}))
	defer service.Close()
	env := Env{Getenv: func(k string) string { return host[k] }, Stdout: io.Discard, Stderr: io.Discard}
	if err := connectHostedRelay(t.Context(), env, []string{"--service", service.URL, "--signup"}, service.Client().Transport); err != nil {
		t.Fatal(err)
	}
	host.up(t, "--hosted")
	if got := peer.ok(t, "cat", "handoff.md").out; strings.TrimSpace(got) != "from remote" {
		t.Fatal(got)
	}
}

func TestRelayConflicts(t *testing.T) {
	c := newComputer(t)
	for _, flags := range [][]string{{"--domain", "drive.example.com"}, {"--lan", "127.0.0.1:0"}, {"--behind-proxy"}, {"--url", "https://example.com"}} {
		args := append([]string{"serve", "--relay", "unused.json"}, flags...)
		if r := bonito(c, "", args...); r.status == 0 || !strings.Contains(r.errOut, "--relay cannot be combined") {
			t.Errorf("%v: %s", args, r.errOut)
		}
	}
}
