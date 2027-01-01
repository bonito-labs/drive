package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"os"

	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/relayregistry"
	"github.com/bonito-labs/drive/internal/server"
)

func TestHostedServiceJoin(t *testing.T) {
	reserve := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	l, a, b := reserve(), reserve(), reserve()
	port := func(l net.Listener) string { return strconv.Itoa(l.Addr().(*net.TCPAddr).Port) }
	dir := filepath.Join(t.TempDir(), "state")
	op := newComputer(t)
	code := op.ok(t, "relay-service", "add", "--data", dir, "--host", "127.0.0.1", "--port", port(a), "--control-port", port(b)).out
	pub, _, err := server.RelayIdentity(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	leaf, err := x509.ParseCertificate(pub.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	roots.AddCert(leaf)
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}
	defer tr.CloseIdleConnections()
	a.Close()
	b.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	ready := make(chan struct{})
	lock, err := tryLock(filepath.Join(dir, "service.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	reserved, first := reserveHostedPorts(t)
	reserved.Close()
	cfg := hostedOptions{bind: "127.0.0.1", host: "127.0.0.1", first: first, capacity: 1, rate: 1048576, tls: &tls.Config{Certificates: []tls.Certificate{pub}}}
	go func() { done <- serveHosted(ctx, dir, l, cfg, func() { close(ready) }) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(10 * time.Second):
		t.Fatal("startup timeout")
	}
	for _, path := range []string{"/operator", "/metrics"} {
		resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Post("https://"+l.Addr().String()+path, "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 404 {
			t.Fatalf("public %s: %d", path, resp.StatusCode)
		}
	}
	host := newComputer(t)
	env := Env{Stdin: strings.NewReader(code), Stdout: io.Discard, Stderr: io.Discard, Getenv: func(k string) string { return host[k] }}
	if err := connectHostedRelay(ctx, env, []string{"--service", "https://" + l.Addr().String()}, tr); err != nil {
		t.Fatal(err)
	}
	host.up(t, "--hosted")
	waitRelay(t, host, true)
	peer := newComputer(t)
	peer.ok(t, "join", linkIn(t, host.ok(t, "invite", "--me").out))
	if r := bonito(peer, "delivered", "put", "-", "pilot.md"); r.status != 0 {
		t.Fatal(r.errOut)
	}
	if strings.TrimSpace(host.ok(t, "cat", "pilot.md").out) != "delivered" {
		t.Fatal("missing upload")
	}
	second := newComputer(t)
	env.Getenv = func(k string) string { return second[k] }
	env.Stdin = strings.NewReader("")
	if err := connectHostedRelay(ctx, env, []string{"--service", "https://" + l.Addr().String(), "--signup"}, tr); err != nil {
		t.Fatal(err)
	}
	second.up(t, "--hosted")
	waitRelay(t, second, true)
	if n, err := relayregistry.Reap(dir, time.Now().Add(48*time.Hour), defaultSignupTTL, nil, nil); err != nil || n != 0 {
		t.Fatalf("a registered drive became eligible for expiry: %d, %v", n, err)
	}
	if r := op.ok(t, "relay-service", "list", "--data", dir); !strings.Contains(r.out, "127.0.0.1:"+strconv.Itoa(first)) {
		t.Fatal("missing new tenant")
	}
	if r := op.ok(t, "relay-service", "metrics", "--data", dir); !strings.Contains(r.out, "bonito_relay_drives 2") || !strings.Contains(r.out, "bonito_relay_bytes_total ") {
		t.Fatal("missing metrics")
	}
	op.ok(t, "relay-service", "remove", "--data", dir, "--port", strconv.Itoa(first))
	second.ok(t, "down")
	op.ok(t, "relay-service", "add", "--data", dir, "--host", "127.0.0.1", "--port", strconv.Itoa(first), "--control-port", strconv.Itoa(first+1))
	if strings.TrimSpace(peer.ok(t, "cat", "pilot.md").out) != "delivered" {
		t.Fatal("first tenant interrupted")
	}
	host.ok(t, "down")
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown timeout")
	}
	lock.Close()
	op.ok(t, "relay-service", "remove", "--data", dir, "--port", port(a))
}

func TestHostedFlags(t *testing.T) {
	c := newComputer(t)
	for _, command := range []string{"up", "serve"} {
		if r := bonito(c, "", command, "--hosted"); r.status == 0 || !strings.Contains(r.errOut, "relay-connect") {
			t.Fatalf("%s missing enrollment: %s", command, r.errOut)
		}
		if r := bonito(c, "", command, "--hosted", "--relay", "unused"); r.status == 0 || !strings.Contains(r.errOut, "choose --hosted") {
			t.Fatalf("%s conflicting options: %s", command, r.errOut)
		}
	}
}

func TestHostedOperatorCommandsForPeople(t *testing.T) {
	for _, command := range []string{"relay-service add", "relay-service remove", "relay-service serve", "relay-service list", "relay-service metrics", "relay", "relay-connect"} {
		if !forPeople(command, nil) || forPeople(command, []string{"--help"}) {
			t.Errorf("unexpected connected agent access for %s", command)
		}
	}
}

type relayReady chan string

func (ch relayReady) Write(b []byte) (int, error) { ch <- string(b); return len(b), nil }

// Exercise actual CLI parsing, certificate loading, and the operator lock,
// including startup with the empty signup host used by the packaged unit.
func TestHostedServiceEmpty(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "relay")
	public := t.TempDir()
	if _, _, err := server.RelayIdentity(public); err != nil {
		t.Fatal(err)
	}
	c := newComputer(t)
	ready := make(relayReady, 1)
	env := Env{Getenv: func(k string) string { return c[k] }, Stdout: io.Discard, Stderr: ready}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- operateRelay(ctx, env, "serve", []string{"--data", dir, "--listen", "127.0.0.1:0", "--signup-host=", "--max-connections", "1024", "--cert", filepath.Join(public, "identity", "tls.crt"), "--key", filepath.Join(public, "identity", "tls.key")})
	}()
	select {
	case msg := <-ready:
		if !strings.Contains(msg, "Serving relay enrollment") {
			t.Fatal(msg)
		}
	case err := <-done:
		t.Fatal(err)
	case <-time.After(10 * time.Second):
		t.Fatal("startup timeout")
	}
	if got := c.ok(t, "relay-service", "metrics", "--data", dir).out; !strings.Contains(got, "bonito_relay_drives 0") {
		t.Fatal("empty service not ready")
	}
	if result := c.run("relay-service", "serve", "--data", dir); result.status == 0 || !strings.Contains(result.errOut, "cannot lock") {
		t.Fatal("second instance did not respect operator lock")
	}
	if result := c.run("relay", "--data", dir, "--host", "127.0.0.1"); result.status == 0 || !strings.Contains(result.errOut, "cannot lock") {
		t.Fatal("single-host relay used the running service's identity")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown timeout")
	}
	if _, err := os.Stat(filepath.Join(dir, "operator.json")); !os.IsNotExist(err) {
		t.Fatal("operator endpoint left behind")
	}
}

func TestHostedConnectionLimit(t *testing.T) {
	c := newComputer(t)
	for _, ttl := range []string{"-1s", "0", "500ms"} {
		r := c.run("relay-service", "serve", "--data", t.TempDir(), "--signup-ttl", ttl)
		if r.status != ExitUsage || !strings.Contains(r.errOut, "--signup-ttl") {
			t.Errorf("signup lifetime %s: %+v", ttl, r)
		}
	}
	for _, limit := range []string{"-1", "0", "65536"} {
		r := c.run("relay-service", "serve", "--data", t.TempDir(), "--max-connections", limit)
		if r.status != ExitUsage || !strings.Contains(r.errOut, "--max-connections") {
			t.Errorf("limit %s: %+v", limit, r)
		}
	}
}
