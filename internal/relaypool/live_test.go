package relaypool

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/relay"
)

func TestLiveMembership(t *testing.T) {
	s := httptest.NewTLSServer(http.NotFoundHandler())
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	pool, err := NewLive(ctx, "127.0.0.1", s.TLS.Certificates[0], nil, relay.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	dial := func(tenant Tenant) (net.Conn, net.Conn) {
		t.Helper()
		d := tls.Dialer{Config: &tls.Config{RootCAs: roots}}
		host, err := d.DialContext(ctx, "tcp", tenant.Control)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { host.Close() })
		host.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err = io.WriteString(host, "BONITO/1 "+tenant.Token+"\n"); err != nil {
			t.Fatal(err)
		}
		client, err := net.DialTimeout("tcp", tenant.Public, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { client.Close() })
		client.SetDeadline(time.Now().Add(5 * time.Second))
		frames := make([]byte, len("READY\nSTART\n"))
		if _, err := io.ReadFull(host, frames); err != nil || string(frames) != "READY\nSTART\n" {
			t.Fatalf("registration failed: %q %v", frames, err)
		}
		return client, host
	}
	a, b := reserve(t), reserve(t)
	first := Tenant{a.Addr().String(), b.Addr().String(), rand.Text()}
	a.Close()
	b.Close()
	if err := pool.Add(first); err != nil {
		t.Fatal(err)
	}
	c, h := dial(first)
	check := func() {
		t.Helper()
		msg := rand.Text()
		if _, err := io.WriteString(c, msg); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len(msg))
		if _, err := io.ReadFull(h, buf); err != nil || string(buf) != msg {
			t.Fatalf("first tenant interrupted: %v", err)
		}
	}
	pub, ctl := reserve(t), reserve(t)
	second := Tenant{pub.Addr().String(), ctl.Addr().String(), rand.Text()}
	pub.Close()
	if err := pool.Add(second); err == nil {
		t.Fatal("control bind conflict accepted")
	}
	check()
	ctl.Close()
	if err := pool.Add(second); err != nil {
		t.Fatal(err)
	}
	_, other := dial(second)
	check()
	if err := pool.Remove(second.Public); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("removed tenant still connected: %v", err)
	}
	if err := pool.Remove(second.Public); err == nil {
		t.Fatal("removed unknown drive")
	}
	check()
	second.Token = rand.Text()
	if err := pool.Add(second); err != nil {
		t.Fatal(err)
	}
	dial(second)
	check()
	cancel()
	select {
	case err := <-pool.Done():
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stop timed out")
	}
	if err := pool.Add(second); err == nil {
		t.Fatal("added after shutdown")
	}
}

func TestLiveListenerFailure(t *testing.T) {
	s := httptest.NewTLSServer(http.NotFoundHandler())
	defer s.Close()
	a, b := reserve(t), reserve(t)
	drive := Tenant{a.Addr().String(), b.Addr().String(), rand.Text()}
	a.Close()
	b.Close()
	pool, err := NewLive(t.Context(), "127.0.0.1", s.TLS.Certificates[0], []Tenant{drive}, relay.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	pool.active[drive.Public].public.Close()
	select {
	case err := <-pool.Done():
		if err == nil {
			t.Fatal("missing listener error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("listener failure did not stop pool")
	}
	l, err := net.Listen("tcp", drive.Control)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
}

func TestNewLiveCanceled(t *testing.T) {
	s := httptest.NewTLSServer(nil)
	defer s.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pool, err := NewLive(ctx, "127.0.0.1", s.TLS.Certificates[0], nil, relay.Options{})
	if pool != nil {
		pool.Close()
		t.Fatal("created a pool after cancellation")
	}
	if err != context.Canceled {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}
