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
	"sync/atomic"
	"testing"
	"testing/synctest"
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
	var metrics Metrics
	var attempts atomic.Int32
	opt := Options{BytesPerSecond: 1024, Metrics: &metrics, OnRegister: func(ctx context.Context, secret string) error {
		if secret != "test-secret" || ctx.Err() != nil {
			t.Error("unexpected registration")
		}
		if attempts.Add(1) == 1 {
			return io.ErrShortWrite
		}
		return nil
	}}
	go func() {
		stopped <- ServeWithOptions(ctx, public, control, "test-secret", opt)
	}()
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
	if attempts.Load() != 0 {
		t.Fatal("attempted to persist an unauthenticated registration")
	}
	unsaved := register("test-secret")
	if n, err := unsaved.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		t.Fatalf("registration was acknowledged before persistence: %d, %v", n, err)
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
	if attempts.Load() != 2 {
		t.Fatal("expected a single retry and no further writes")
	}
	checkMetrics := func(want ...string) {
		t.Helper()
		w := httptest.NewRecorder()
		metrics.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		for _, metric := range want {
			if !strings.Contains(w.Body.String(), "\nbonito_relay_"+metric+"\n") {
				t.Fatalf("missing %s in %s", metric, w.Body)
			}
		}
	}
	checkMetrics("active_streams 1", "waiting_hosts 1", "streams_total 1", "registrations_total 2", "rejections_total 2")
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
	// The peer can read a reply before Write returns to the metered writer.
	// Serve waits for both directions to finish before returning.
	checkMetrics("active_streams 0", "waiting_hosts 0", "streams_total 1", "bytes_total 14")
}

func TestSharedBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var metrics Metrics
		opts := Options{BytesPerSecond: 100, Metrics: &metrics}
		drive := newTraffic(opts)
		now := time.Now()
		write := func(drive traffic, n int) {
			w := meteredWriter{t.Context(), io.Discard, drive}
			if _, err := w.Write(make([]byte, n)); err != nil {
				t.Fatal(err)
			}
		}
		write(drive, 10)
		write(newTraffic(opts), 10) // another drive has a full burst
		if time.Since(now) != 0 {
			t.Fatal("drive budgets not independent")
		}
		write(drive, 50) // another stream on the first drive shares its budget
		if time.Since(now) != 500*time.Millisecond || metrics.bytes.Load() != 70 {
			t.Fatalf("elapsed %v, bytes %d", time.Since(now), metrics.bytes.Load())
		}
	})
}

func TestBandwidthCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		d := newTraffic(Options{BytesPerSecond: 1})
		a, b := net.Pipe()
		c, e := net.Pipe()
		defer a.Close()
		defer e.Close()
		done := make(chan struct{})
		go func() { d.splice(ctx, b, c); close(done) }()
		now := time.Now()
		if _, err := a.Write([]byte("abc")); err != nil {
			t.Fatal(err)
		}
		expect(t, e, "a")
		synctest.Wait()
		cancel()
		<-done
		if time.Since(now) != 0 || d.stats.bytes.Load() != 1 {
			t.Fatal("cancel did not interrupt the bandwidth wait")
		}
	})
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

// Simulate EOF reaching the idle reader just as the relay interrupts it.
type disconnectAtPair struct{ net.Conn }

func (c disconnectAtPair) Read(p []byte) (int, error) {
	c.Conn.Read(p)
	return 0, io.EOF
}

func TestPairReleasesClientOnConcurrentDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host, peer := net.Pipe()
		defer host.Close()
		defer peer.Close()
		clients := make(chan *clientConn)
		result := make(chan *clientConn, 1)
		go func() { result <- pair(t.Context(), disconnectAtPair{host}, clients) }()
		expect(t, peer, "READY\n")
		client := &clientConn{done: make(chan bool, 1)}
		clients <- client
		if <-result != nil {
			t.Fatal("paired a disconnected host")
		}
		select {
		case used := <-client.done:
			if used {
				t.Fatal("client marked used before START")
			}
		default:
			t.Fatal("client was not released for another host")
		}
	})
}
