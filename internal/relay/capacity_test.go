package relay

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// Use real TLS over in-memory connections so the test can exceed both
// former socket caps even on machines with low file descriptor limits.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{} }
func (l *pipeListener) dial(t *testing.T) net.Conn {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close() })
	a.SetDeadline(time.Now().Add(10 * time.Second))
	select {
	case l.conns <- b:
	case <-l.closed:
		t.Fatal("relay listener stopped")
	case <-time.After(10 * time.Second):
		t.Fatal("relay stalled")
	}
	return a
}

func TestConnectionCapacity(t *testing.T) {
	s := httptest.NewTLSServer(http.NotFoundHandler())
	defer s.Close()
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	cfg := &tls.Config{RootCAs: roots, ServerName: "127.0.0.1"}
	for _, tc := range []struct {
		name          string
		option, limit int
	}{{"default", 0, 256}, {"small", 1, 1}, {"raised", 321, 321}} {
		t.Run(tc.name, func(t *testing.T) {
			public := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
			control := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			var m Metrics
			go func() {
				done <- ServeWithOptions(ctx, public, tls.NewListener(control, s.TLS), "test", Options{MaxConnections: tc.option, Metrics: &m})
			}()
			var sockets []net.Conn
			for i := range tc.limit {
				raw := control.dial(t)
				host := tls.Client(raw, cfg)
				if _, err := io.WriteString(host, "BONITO/1 test\n"); err != nil {
					t.Fatalf("registration %d: %v", i, err)
				}
				expect(t, host, "READY\n")
				client := public.dial(t)
				expect(t, host, "START\n")
				if _, err := client.Write([]byte("x")); err != nil {
					t.Fatal(err)
				}
				expect(t, host, "x")
				sockets = append(sockets, raw, client)
			}
			excess := public.dial(t)
			if _, err := excess.Read(make([]byte, 1)); err != io.EOF {
				t.Fatalf("excess connection: %v", err)
			}
			if m.active.Load() != int64(tc.limit) || m.rejected.Load() != 1 {
				t.Fatalf("active %d rejected %d", m.active.Load(), m.rejected.Load())
			}
			for _, c := range sockets {
				c.Close()
			}
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("shutdown stalled")
			}
		})
	}
}
