package relayhost

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/relay"
)

func TestRelayHandoff(t *testing.T) {
	// Use httptest's trusted test certificate for both TLS layers.
	s := httptest.NewTLSServer(nil)
	defer s.Close()
	client := s.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	listen := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		return l
	}
	public, control := listen(), tls.NewListener(listen(), s.TLS)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	relayDone := make(chan error, 1)
	go func() { relayDone <- relay.Serve(ctx, public, control, "test-token") }()
	streams := make(chan net.Conn)
	ready := make(chan struct{})
	cfg := Config{
		Relay: control.Addr().String(), TLSConfig: client, Token: "wrong-token",
		Ready: func() { close(ready) },
		Accept: func(ctx context.Context, c net.Conn) error {
			select {
			case streams <- c:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
	if err := Run(ctx, cfg); err == nil || strings.Contains(err.Error(), cfg.Token) {
		t.Fatal("wrong token accepted or included in error")
	}
	cfg.Token = "test-token"
	var states []bool
	cfg.Status = func(connected bool) { states = append(states, connected) }
	hostCtx, stopHost := context.WithCancel(ctx)
	defer stopHost()
	hostDone := make(chan error, 1)
	go func() { hostDone <- Run(hostCtx, cfg) }()
	select {
	case <-ready:
	case err := <-hostDone:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Exhaust the original waiting pool. The last stream must remain
	// usable by the listener even after all waiting registrations close.
	for i := range waiting + 1 {
		raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", public.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		var host net.Conn
		select {
		case host = <-streams:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		defer host.Close()
		if i == waiting {
			stopHost()
			if err := <-hostDone; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		}
		deadline, _ := ctx.Deadline()
		raw.SetDeadline(deadline)
		host.SetDeadline(deadline)
		outer := client.Clone()
		outer.ServerName = "127.0.0.1"
		peer, server := tls.Client(raw, outer), tls.Server(host, s.TLS)
		reply := make(chan error, 1)
		go func() {
			_, err := io.WriteString(server, "hello")
			reply <- err
		}()
		var b [5]byte
		if _, err := io.ReadFull(peer, b[:]); err != nil || string(b[:]) != "hello" {
			t.Fatalf("stream %d: %q, %v", i, b, err)
		}
		if err := <-reply; err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	if err := <-relayDone; err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(states, []bool{true, false}) {
		t.Fatalf("healthy handoffs changed relay status: %v", states)
	}
}

func TestCancelDuringRegistration(t *testing.T) {
	s := httptest.NewTLSServer(nil)
	defer s.Close()
	l, err := tls.Listen("tcp", "127.0.0.1:0", s.TLS)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{
			Relay: l.Addr().String(), Token: "test-token",
			TLSConfig: s.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
			Ready:     func() { t.Error("ready without registration") },
			Accept:    func(context.Context, net.Conn) error { return nil },
		})
	}()
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(c, make([]byte, len("BONITO/1 test-token\n"))); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("registration cancellation returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("registration still waiting for READY")
	}
}

func TestRetryInitialUntilCanceled(t *testing.T) {
	// The host must retry after a failed connection even if no standby was
	// established. Once canceled it must not wait out registration backoff.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	attempts := make(chan struct{}, 2)
	go func() {
		for range 2 {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
			attempts <- struct{}{}
		}
	}()
	status := make(chan bool, 4)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{
			Relay: l.Addr().String(), Token: "test-token", RetryInitial: true,
			Status: func(ok bool) { status <- ok },
			Accept: func(context.Context, net.Conn) error { return nil },
		})
	}()
	for range 2 {
		select {
		case <-attempts:
		case <-ctx.Done():
			t.Fatal("no retry after initial registration failed")
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled worker returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not stop retrying")
	}
	if len(status) != 1 || <-status {
		t.Fatal("expected a single disconnected notification")
	}
}
