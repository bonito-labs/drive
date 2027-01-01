package relay

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func listen(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func expect(t *testing.T, c net.Conn, want string) {
	t.Helper()
	b := make([]byte, len(want))
	if _, err := io.ReadFull(c, b); err != nil || string(b) != want {
		t.Fatalf("got %q, %v, want %q", b, err, want)
	}
}

func TestServe(t *testing.T) {
	// The test server provides a locally trusted loopback certificate.
	s := httptest.NewTLSServer(http.NotFoundHandler())
	defer s.Close()
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	control := tls.NewListener(listen(t), &tls.Config{Certificates: s.TLS.Certificates})
	public := listen(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- Serve(ctx, public, control, "test-secret") }()
	register := func(secret string) net.Conn {
		t.Helper()
		c, err := tls.Dial("tcp", control.Addr().String(), &tls.Config{RootCAs: roots})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		c.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.WriteString(c, "BONITO/1 "+secret+"\n"); err != nil {
			t.Fatal(err)
		}
		return c
	}
	bad := register("other-value")
	if n, err := bad.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("wrong registration: %d, %v", n, err)
	}
	host := register("test-secret")
	expect(t, host, "READY\n")
	c, err := net.Dial("tcp", public.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(c, "hello\x00\n")
	expect(t, host, "START\nhello\x00\n")
	io.WriteString(host, "reply\x00\n")
	expect(t, c, "reply\x00\n")
	// Shutdown must unblock an established stream, a waiting control, and
	// a pending handshake before Serve returns.
	expect(t, register("test-secret"), "READY\n")
	stalled, err := net.Dial("tcp", control.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer stalled.Close()
	cancel()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("relay shutdown stalled")
	}
}

func TestWaitingHostDisconnect(t *testing.T) {
	host, other := net.Pipe()
	defer host.Close()
	defer other.Close()
	done := make(chan *clientConn, 1)
	go func() { done <- pair(t.Context(), host, nil) }()
	other.SetDeadline(time.Now().Add(5 * time.Second))
	expect(t, other, "READY\n")
	other.Close()
	select {
	case c := <-done:
		if c != nil {
			t.Fatal("paired disconnected host")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiting host was not released")
	}
}

func TestSecret(t *testing.T) {
	for _, secret := range []string{"", "a\r", "a\nb", strings.Repeat("x", 1025)} {
		if ValidSecret(secret) {
			t.Error("accepted invalid secret")
		}
	}
}
