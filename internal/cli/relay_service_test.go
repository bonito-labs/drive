package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
	go func() { done <- serveHosted(ctx, dir, "127.0.0.1", l, pub, func() { close(ready) }) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(10 * time.Second):
		t.Fatal("startup timeout")
	}
	host := newComputer(t)
	env := Env{Stdin: strings.NewReader(code), Stdout: io.Discard, Stderr: io.Discard, Getenv: func(k string) string { return host[k] }}
	if err := connectHostedRelay(ctx, env, []string{"--service", "https://" + l.Addr().String()}, tr); err != nil {
		t.Fatal(err)
	}
	host.up(t, "--hosted")
	peer := newComputer(t)
	peer.ok(t, "join", linkIn(t, host.ok(t, "invite", "--me").out))
	if r := bonito(peer, "delivered", "put", "-", "pilot.md"); r.status != 0 {
		t.Fatal(r.errOut)
	}
	if strings.TrimSpace(host.ok(t, "cat", "pilot.md").out) != "delivered" {
		t.Fatal("missing upload")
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
	for _, command := range []string{"relay-service add", "relay-service remove", "relay-service serve", "relay-connect"} {
		if !forPeople(command, nil) || forPeople(command, []string{"--help"}) {
			t.Errorf("unexpected connected agent access for %s", command)
		}
	}
}
