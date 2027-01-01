package cli

import (
	"context"
	"crypto/tls"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/relayhost"
	"github.com/bonito-labs/drive/internal/server"
)

// Reserve an operator pair and two adjacent signup pairs below the usual
// ephemeral port range. Keep the operator's public port busy through startup.
func reserveHostedPorts(t *testing.T) (net.Listener, int) {
	t.Helper()
	for range 50 {
		base := 20000 + rand.IntN(10000)
		var held []net.Listener
		for i := range 6 {
			l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(base+i))
			if err != nil {
				break
			}
			held = append(held, l)
		}
		for i, l := range held {
			if i != 0 || len(held) != 6 {
				l.Close()
			}
		}
		if len(held) == 6 {
			t.Cleanup(func() { held[0].Close() })
			return held[0], base
		}
	}
	t.Fatal("could not reserve six adjacent loopback ports")
	return nil, 0
}

// Register using the host's real authenticated handshake, then go offline
// immediately. A later sweep must remember the registration after disconnect.
func registerHostedOnce(t *testing.T, cfg *server.RelayConfig) {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	err := relayhost.Run(ctx, relayhost.Config{
		Relay: cfg.Control, Token: cfg.Token, TLSConfig: client.PinnedTLS(cfg.Pin),
		Ready:  stop,
		Accept: func(context.Context, net.Conn) error { return net.ErrClosed },
	})
	if err != context.Canceled {
		t.Fatalf("register %s: %v", cfg.Public, err)
	}
}

func TestHostedRelayLifecycle(t *testing.T) {
	const host = "127.0.0.1"
	busy, base := reserveHostedPorts(t)
	dir := filepath.Join(t.TempDir(), "state")
	op := newComputer(t)
	code := op.ok(t, "relay-service", "add", "--data", dir, "--host", host,
		"--port", strconv.Itoa(base), "--control-port", strconv.Itoa(base+1)).out
	// Force list and metrics through the private operator endpoint.
	lock, err := tryLock(filepath.Join(dir, "service.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	l, err := net.Listen("tcp", host+":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	cert, pin, err := server.RelayIdentity(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := hostedOptions{
		bind: host, host: host, first: base + 2, capacity: 2, signupTTL: 2 * time.Second,
		tls: &tls.Config{Certificates: []tls.Certificate{cert}},
	}
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- serveHosted(ctx, dir, l, cfg, func() { close(ready) })
	}()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("service shutdown: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("service shutdown timed out")
		}
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("service exited during startup: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("service startup timed out")
	}

	tr := &http.Transport{TLSClientConfig: client.PinnedTLS(pin)}
	defer tr.CloseIdleConnections()
	enroll := func(code string) *server.RelayConfig {
		t.Helper()
		drive := newComputer(t)
		env := Env{
			Stdin: strings.NewReader(code), Stdout: io.Discard, Stderr: io.Discard,
			Getenv: func(k string) string { return drive[k] },
		}
		args := []string{"--service", "https://" + l.Addr().String()}
		if code == "" {
			args = append(args, "--signup")
		}
		if err := connectHostedRelay(ctx, env, args, tr); err != nil {
			t.Fatal(err)
		}
		path, err := hostedRelayPath(env)
		if err != nil {
			t.Fatal(err)
		}
		relay, err := server.ReadRelay(path)
		if err != nil {
			t.Fatal(err)
		}
		return relay
	}
	list := func() string { return op.ok(t, "relay-service", "list", "--data", dir).out }
	waitMetric := func(want string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			metrics := op.ok(t, "relay-service", "metrics", "--data", dir).out
			if strings.Contains(metrics, "\n"+want+"\n") {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("waiting for %q, got:\n%s", want, metrics)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}

	protected := enroll("")
	registerHostedOnce(t, protected)
	waitMetric("bonito_relay_unavailable_drives 1")
	pair := busy.Addr().String() + " " + host + ":" + strconv.Itoa(base+1)
	if got := list(); !strings.Contains(got, pair+" (port busy, retrying)\n") || !strings.Contains(got, protected.Public+" "+protected.Control+"\n") {
		t.Fatalf("unexpected drive list while port busy:\n%s", got)
	}
	if err := busy.Close(); err != nil {
		t.Fatal(err)
	}
	waitMetric("bonito_relay_unavailable_drives 0")
	if got := list(); !strings.Contains(got, pair+"\n") || strings.Contains(got, "retrying") {
		t.Fatalf("drive did not recover:\n%s", got)
	}
	registerHostedOnce(t, enroll(code))

	earliestExpiry := time.Now().Add(cfg.signupTTL)
	abandoned := enroll("")
	waitMetric("bonito_relay_drives 3")
	waitMetric("bonito_relay_drives 2")
	if time.Now().Before(earliestExpiry) {
		t.Fatal("signup expired before its configured lifetime")
	}
	if got := list(); strings.Contains(got, abandoned.Public) || !strings.Contains(got, protected.Public) || !strings.Contains(got, pair) {
		t.Fatalf("wrong drive removed by expiry:\n%s", got)
	}
	registerHostedOnce(t, protected)
	replacement := enroll("")
	if replacement.Public != abandoned.Public || replacement.Control != abandoned.Control || replacement.Token == abandoned.Token {
		t.Fatal("expected the expired port pair to be reissued with a fresh token")
	}
	registerHostedOnce(t, replacement)
}
