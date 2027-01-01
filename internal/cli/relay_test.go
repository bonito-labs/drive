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
	"github.com/bonito-labs/drive/internal/server"
)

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

func TestRelayJoin(t *testing.T) {
	reserve := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	a, b := reserve(), reserve()
	public, control := a.Addr().String(), b.Addr().String()
	a.Close()
	b.Close()
	dir := filepath.Join(t.TempDir(), "relay")
	start := func() (string, func()) {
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
	_, shutdown = start()
	defer shutdown()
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
