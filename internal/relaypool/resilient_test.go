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
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/relay"
)

func testCert(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	s := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(s.Close)
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	return s.TLS.Certificates[0], roots
}

// occupied returns a tenant and the listeners holding its ports.
func occupied(t *testing.T) (Tenant, net.Listener, net.Listener) {
	t.Helper()
	pub, ctl := reserve(t), reserve(t)
	return Tenant{pub.Addr().String(), ctl.Addr().String(), rand.Text()}, pub, ctl
}

// connect opens a stream through the drive's relay and returns a function that
// checks it still carries data.
func connect(t *testing.T, roots *x509.CertPool, tenant Tenant) func() {
	t.Helper()
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: &tls.Config{RootCAs: roots}}
	host, err := d.DialContext(t.Context(), "tcp", tenant.Control)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { host.Close() })
	host.SetDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.WriteString(host, "BONITO/1 "+tenant.Token+"\n"); err != nil {
		t.Fatal(err)
	}
	client, err := net.DialTimeout("tcp", tenant.Public, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	client.SetDeadline(time.Now().Add(20 * time.Second))
	expect := func(want string) {
		t.Helper()
		b := make([]byte, len(want))
		if _, err := io.ReadFull(host, b); err != nil || string(b) != want {
			t.Fatalf("got %q %v, want %q", b, err, want)
		}
	}
	expect("READY\nSTART\n")
	return func() {
		t.Helper()
		msg := rand.Text()
		if _, err := io.WriteString(client, msg); err != nil {
			t.Fatal(err)
		}
		expect(msg)
	}
}

func waitUnavailable(t *testing.T, pool *Live, want int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for pool.Unavailable() != want {
		if time.Now().After(deadline) {
			t.Fatalf("%d drives unavailable, want %d", pool.Unavailable(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func assertFree(t *testing.T, addrs ...string) {
	t.Helper()
	for _, addr := range addrs {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatalf("port not released: %v", err)
		}
		l.Close()
	}
}

func TestResilientRecovery(t *testing.T) {
	cert, roots := testCert(t)
	good, a, b := occupied(t)
	// One drive has only its public port busy, the other only its control port.
	first, firstPub, c := occupied(t)
	second, d, secondCtl := occupied(t)
	for _, l := range []net.Listener{a, b, c, d} {
		l.Close()
	}
	pool, err := NewResilient(t.Context(), "127.0.0.1", cert, []Tenant{first, good, second}, relay.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if n := pool.Unavailable(); n != 2 {
		t.Fatalf("%d drives unavailable, want 2", n)
	}
	check := connect(t, roots, good)
	check()
	firstPub.Close()
	waitUnavailable(t, pool, 1)
	connect(t, roots, first)()
	check()
	secondCtl.Close()
	waitUnavailable(t, pool, 0)
	connect(t, roots, second)()
	check()
	// A recovered drive is removed like any other.
	if err := pool.Remove(first.Public); err != nil {
		t.Fatal(err)
	}
	assertFree(t, first.Public, first.Control)
	check()
	pool.Close()
	if err := <-pool.Done(); err != nil {
		t.Fatal(err)
	}
	assertFree(t, good.Public, good.Control, second.Public, second.Control)
}

func TestResilientReservation(t *testing.T) {
	cert, roots := testCert(t)
	good, a, b := occupied(t)
	a.Close()
	b.Close()
	busy, pub, ctl := occupied(t)
	// The public port is free, so only the reservation protects it.
	pub.Close()
	pool, err := NewResilient(t.Context(), "127.0.0.1", cert, []Tenant{busy, good}, relay.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	check := connect(t, roots, good)
	spare, x, y := occupied(t)
	if err := pool.Add(spare); !PortBusy(err) {
		t.Fatalf("new busy allocation: %v", err)
	}
	if n := pool.Unavailable(); n != 1 {
		t.Fatalf("failed Add changed unavailable count to %d", n)
	}
	x.Close()
	y.Close()
	for _, conflict := range []Tenant{
		{busy.Public, spare.Control, rand.Text()},
		{spare.Public, busy.Control, rand.Text()},
		{spare.Public, spare.Control, busy.Token},
	} {
		if err := pool.Add(conflict); err == nil || PortBusy(err) {
			t.Fatalf("reserved assignment reused: %v", err)
		}
	}
	if err := pool.Add(spare); err != nil {
		t.Fatal(err)
	}
	if err := pool.Remove(busy.Public); err != nil {
		t.Fatal(err)
	}
	if n := pool.Unavailable(); n != 0 {
		t.Fatalf("%d drives unavailable after removal", n)
	}
	if err := pool.Remove(busy.Public); err == nil {
		t.Fatal("removed the same drive twice")
	}
	check()
	// The freed assignment can go to a new drive, and no old retry revives it.
	ctl.Close()
	busy.Token = rand.Text()
	if err := pool.Add(busy); err != nil {
		t.Fatal(err)
	}
	connect(t, roots, busy)()
	check()
}

func TestResilientAllBusy(t *testing.T) {
	cert, _ := testCert(t)
	for _, stop := range []string{"close", "cancel"} {
		t.Run(stop, func(t *testing.T) {
			busy, pub, ctl := occupied(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			pool, err := NewResilient(ctx, "127.0.0.1", cert, []Tenant{busy}, relay.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			if stop == "close" {
				pool.Close()
			} else {
				cancel()
			}
			select {
			case err := <-pool.Done():
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("pool did not stop")
			}
			pub.Close()
			ctl.Close()
			pool.retryPending() // A late attempt must not bind after shutdown.
			assertFree(t, busy.Public, busy.Control)
		})
	}
}

func TestResilientFailsFast(t *testing.T) {
	cert, _ := testCert(t)
	good, a, b := occupied(t)
	a.Close()
	b.Close()
	busy, _, _ := occupied(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, start := range map[string]func() (*Live, error){
		"repeated token": func() (*Live, error) {
			return NewResilient(t.Context(), "127.0.0.1", cert, []Tenant{good, {busy.Public, busy.Control, good.Token}}, relay.Options{})
		},
		"bind": func() (*Live, error) {
			return NewResilient(t.Context(), "localhost", cert, []Tenant{good}, relay.Options{})
		},
		// 192.0.2.0/24 is reserved for documentation, so no interface has it.
		"absent address": func() (*Live, error) {
			return NewResilient(t.Context(), "192.0.2.1", cert, []Tenant{good}, relay.Options{})
		},
		"certificate": func() (*Live, error) {
			return NewResilient(t.Context(), "127.0.0.1", tls.Certificate{}, []Tenant{busy}, relay.Options{})
		},
		"bandwidth": func() (*Live, error) {
			return NewResilient(t.Context(), "127.0.0.1", cert, []Tenant{busy}, relay.Options{BytesPerSecond: -1})
		},
		"connections": func() (*Live, error) {
			return NewResilient(t.Context(), "127.0.0.1", cert, []Tenant{busy}, relay.Options{MaxConnections: relay.MaxConnectionsLimit + 1})
		},
		"canceled": func() (*Live, error) {
			return NewResilient(ctx, "127.0.0.1", cert, []Tenant{busy}, relay.Options{})
		},
		"NewLive busy": func() (*Live, error) {
			return NewLive(t.Context(), "127.0.0.1", cert, []Tenant{good, busy}, relay.Options{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool, err := start()
			if err == nil {
				pool.Close()
				t.Fatal("expected an error")
			}
			assertFree(t, good.Public, good.Control)
		})
	}
}

// Retries race with removal, allocation and shutdown while ports come free.
func TestResilientConcurrent(t *testing.T) {
	cert, _ := testCert(t)
	for range 10 {
		var tenants []Tenant
		var held []net.Listener
		for range 8 {
			tenant, pub, ctl := occupied(t)
			tenants = append(tenants, tenant)
			held = append(held, pub, ctl)
		}
		pool, err := NewResilient(t.Context(), "127.0.0.1", cert, tenants, relay.Options{})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Go(func() {
			for _, l := range held {
				l.Close()
			}
		})
		for range 2 {
			wg.Go(func() {
				for range 20 {
					pool.retryPending()
				}
			})
		}
		for _, tenant := range tenants[:4] {
			wg.Go(func() {
				if err := pool.Remove(tenant.Public); err != nil {
					t.Error(err)
				}
				tenant.Token = rand.Text()
				if err := pool.Add(tenant); err != nil && !PortBusy(err) {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		pool.retryPending()
		if n := pool.Unavailable(); n != 0 {
			t.Errorf("%d drives unavailable after ports were freed", n)
		}
		for range 2 {
			wg.Go(func() { pool.retryPending() })
			wg.Go(func() { pool.Close() })
		}
		wg.Wait()
		if err := <-pool.Done(); err != nil {
			t.Fatal(err)
		}
		for _, tenant := range tenants {
			assertFree(t, tenant.Public, tenant.Control)
		}
	}
}
