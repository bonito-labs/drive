package cli

import (
	"context"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/server"
)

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
