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
)

func reserve(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func TestIsolation(t *testing.T) {
	s := httptest.NewTLSServer(http.NotFoundHandler())
	defer s.Close()
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	var tenants []Tenant
	var listeners []net.Listener
	for range 2 {
		pub, ctl := reserve(t), reserve(t)
		listeners = append(listeners, pub, ctl)
		tenants = append(tenants, Tenant{pub.Addr().String(), ctl.Addr().String(), rand.Text()})
	}
	for _, l := range listeners {
		l.Close()
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- Serve(ctx, "127.0.0.1", tenants, s.TLS.Certificates[0], func() { close(ready) }) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	register := func(addr, token string) net.Conn {
		t.Helper()
		d := tls.Dialer{Config: &tls.Config{RootCAs: roots}}
		c, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		c.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.WriteString(c, "BONITO/1 "+token+"\n"); err != nil {
			t.Fatal(err)
		}
		return c
	}
	expect := func(c net.Conn, want string) {
		t.Helper()
		b := make([]byte, len(want))
		if _, err := io.ReadFull(c, b); err != nil || string(b) != want {
			t.Fatalf("got %q %v, want %q", b, err, want)
		}
	}
	var hosts []net.Conn
	for i, tenant := range tenants {
		bad := register(tenant.Control, tenants[1-i].Token)
		if _, err := bad.Read(make([]byte, 1)); err != io.EOF {
			t.Fatalf("cross-tenant registration: %v", err)
		}
		host := register(tenant.Control, tenant.Token)
		expect(host, "READY\n")
		hosts = append(hosts, host)
	}
	// Both hosts are ready. Dial in reverse order so a shared FIFO would fail.
	for _, i := range []int{1, 0} {
		c, err := net.DialTimeout("tcp", tenants[i].Public, 3*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		payload := rand.Text()
		if _, err := io.WriteString(c, payload); err != nil {
			t.Fatal(err)
		}
		expect(hosts[i], "START\n"+payload)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pool did not stop")
	}
	for _, c := range hosts {
		if _, err := c.Read(make([]byte, 1)); err != io.EOF {
			t.Fatalf("expected closed host connection: %v", err)
		}
	}
}

func TestPartialBind(t *testing.T) {
	s := httptest.NewTLSServer(http.NotFoundHandler())
	defer s.Close()
	pub, ctl := reserve(t), reserve(t)
	tenant := Tenant{pub.Addr().String(), ctl.Addr().String(), rand.Text()}
	pub.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := Serve(ctx, "127.0.0.1", []Tenant{tenant}, s.TLS.Certificates[0], func() { t.Error("ready after partial bind"); cancel() }); err == nil {
		t.Fatal("expected bind error")
	}
	l, err := net.Listen("tcp", tenant.Public)
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
}

func TestInvalidTenants(t *testing.T) {
	a := Tenant{"relay.test:1000", "relay.test:1001", rand.Text()}
	for _, b := range []Tenant{
		{"relay.test:1002", "relay.test:1003", a.Token},
		{"another.test:01001", "relay.test:1003", rand.Text()},
		{"relay.test:1002", "relay.test:1002", rand.Text()},
		{"relay.test:1002", "relay.test:0", rand.Text()},
		{"relay.test:1002", "relay.test:1003", ""},
	} {
		if err := validate([]Tenant{a, b}); err == nil {
			t.Fatal("accepted invalid tenants")
		}
	}
}
