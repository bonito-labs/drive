// Package relay pairs a public TCP connection with an outbound connection
// from one Bonito server. The public stream is still Bonito's pinned HTTPS.
package relay

import (
	"bufio"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	handshakeTimeout      = 10 * time.Second
	maxWaiting            = 64
	DefaultMaxConnections = 256
	MaxConnectionsLimit   = 65535
)

// ValidSecret reports whether a registration secret fits the line protocol.
func ValidSecret(secret string) bool {
	return len(secret) > 0 && len(secret) <= 1024 && !strings.ContainsAny(secret, "\r\n")
}

// Serve owns both listeners. Public accepts plain TCP carrying the original
// HTTPS stream. Control must be a TLS listener. Each host connection carries
// exactly one client. Only the host sends the registration secret.
func Serve(ctx context.Context, public, control net.Listener, secret string) error {
	return ServeWithOptions(ctx, public, control, secret, Options{})
}

// ServeWithOptions runs a single drive with its own bandwidth budget.
func ServeWithOptions(ctx context.Context, public, control net.Listener, secret string, options Options) error {
	defer public.Close()
	defer control.Close()
	if options.BytesPerSecond < 0 {
		return errors.New("negative relay bandwidth limit")
	}
	maxPublic := options.MaxConnections
	if maxPublic == 0 {
		maxPublic = DefaultMaxConnections
	}
	if maxPublic < 1 || maxPublic > MaxConnectionsLimit {
		return errors.New("invalid relay connection limit")
	}
	traffic := newTraffic(options)
	stats := traffic.stats
	if !ValidSecret(secret) {
		return errors.New("invalid relay secret")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Hosts normally keep several registrations ready. Serialize the first
	// durable acknowledgement and skip disk work after it succeeds.
	var registerMu sync.Mutex
	register := func() bool {
		registerMu.Lock()
		defer registerMu.Unlock()
		if options.OnRegister != nil {
			if err := options.OnRegister(ctx, secret); err != nil {
				return false
			}
			options.OnRegister = nil
		}
		return true
	}
	waiting := make(chan struct{}, maxWaiting)
	clients := make(chan *clientConn)
	var wg sync.WaitGroup
	stopped := make(chan error, 2)
	accept := func(l net.Listener, limit int, handle func(net.Conn)) {
		slots := make(chan struct{}, limit)
		for {
			c, err := l.Accept()
			if err != nil {
				stopped <- err
				return
			}
			select {
			case slots <- struct{}{}:
				wg.Go(func() {
					defer func() { <-slots }()
					stop := context.AfterFunc(ctx, func() { c.Close() })
					defer stop()
					defer c.Close()
					handle(c)
				})
			default:
				stats.rejected.Add(1)
				c.Close()
			}
		}
	}
	wg.Go(func() {
		accept(public, maxPublic, func(c net.Conn) {
			client := &clientConn{Conn: c, done: make(chan bool), deadline: time.Now().Add(handshakeTimeout)}
			// The host registers another connection as soon as one is used.
			// Give it a moment to catch up with simultaneous clients.
			timeout := time.After(time.Until(client.deadline))
			for {
				select {
				case clients <- client:
					// A stale registration can disappear during START. Retry
					// only if the handler never touched the public stream.
					if <-client.done {
						return
					}
					if !time.Now().Before(client.deadline) {
						stats.timeouts.Add(1)
						return
					}
				case <-timeout:
					stats.timeouts.Add(1)
					return
				case <-ctx.Done():
					return
				}
			}
		})
	})
	wg.Go(func() {
		// Each paired client occupies one control connection. Preserve space
		// for standby registrations even when the public side is full.
		accept(control, maxWaiting+maxPublic, func(host net.Conn) {
			if _, ok := host.(*tls.Conn); !ok {
				stats.rejected.Add(1)
				return
			}
			host.SetDeadline(time.Now().Add(handshakeTimeout))
			r := bufio.NewReaderSize(host, 2048)
			line, err := r.ReadSlice('\n')
			if err != nil || r.Buffered() != 0 || subtle.ConstantTimeCompare(line, []byte("BONITO/1 "+secret+"\n")) != 1 {
				stats.rejected.Add(1)
				return
			}
			if !register() {
				stats.rejected.Add(1)
				return
			}
			select {
			case waiting <- struct{}{}:
				stats.registrations.Add(1)
				stats.waiting.Add(1)
			default:
				stats.rejected.Add(1)
				return
			}
			client := pair(ctx, host, clients)
			stats.waiting.Add(-1)
			<-waiting
			if client != nil {
				host.SetWriteDeadline(client.deadline)
				if _, err := io.WriteString(host, "START\n"); err != nil {
					client.done <- false
					return
				}
				host.SetDeadline(time.Time{})
				traffic.splice(ctx, host, client)
				client.done <- true
			}
		})
	})
	var err error
	select {
	case <-ctx.Done():
	case err = <-stopped:
	}
	cancel()
	public.Close()
	control.Close()
	wg.Wait()
	return err
}

type clientConn struct {
	net.Conn
	done     chan bool // true once used, false if safe to retry
	deadline time.Time
}

// The idle read releases the slot if a waiting host goes away. No host
// bytes are expected until START, so stop the read before forwarding data.
func pair(ctx context.Context, host net.Conn, clients <-chan *clientConn) *clientConn {
	if _, err := io.WriteString(host, "READY\n"); err != nil {
		return nil
	}
	host.SetDeadline(time.Time{})
	disconnected := make(chan error, 1)
	go func() {
		var one [1]byte
		_, err := host.Read(one[:])
		disconnected <- err
	}()
	select {
	case <-ctx.Done():
		host.Close()
		<-disconnected
	case <-disconnected:
	case c := <-clients:
		host.SetReadDeadline(time.Now())
		// Only our deadline should interrupt the idle read. EOF or
		// unsolicited data means this registration is unusable.
		if err := <-disconnected; errors.Is(err, os.ErrDeadlineExceeded) {
			return c
		}
		c.done <- false
	}
	return nil
}

// Splice forwards a full-duplex stream until either side closes or ctx ends.
// Both connections are closed before it returns.
func Splice(ctx context.Context, a, b net.Conn) {
	newTraffic(Options{}).splice(ctx, a, b)
}

func (t traffic) splice(ctx context.Context, a, b net.Conn) {
	t.stats.streams.Add(1)
	t.stats.active.Add(1)
	defer t.stats.active.Add(-1)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan struct{})
	closeBoth := func() {
		a.Close()
		b.Close()
	}
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	go func() {
		io.Copy(meteredWriter{ctx, a, t}, b)
		cancel()
		close(done)
	}()
	io.Copy(meteredWriter{ctx, b, t}, a)
	cancel()
	closeBoth()
	<-done
}
