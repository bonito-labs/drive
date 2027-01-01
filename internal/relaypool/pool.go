// Package relaypool runs independent Bonito relays on one machine.
package relaypool

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/bonito-labs/drive/internal/relay"
)

// A busy pair is retried soon after startup, then less often until it is free.
const (
	firstRetry = 500 * time.Millisecond
	maxRetry   = 30 * time.Second
)

// Tenant reserves two advertised host:port endpoints for one drive server.
type Tenant struct {
	Public, Control, Token string
}

func validate(tenants []Tenant) error {
	if len(tenants) == 0 {
		return errors.New("no relay tenants configured")
	}
	ports := make(map[uint64]bool)
	tokens := make(map[string]bool)
	for i, t := range tenants {
		if len(t.Token) < 26 || !relay.ValidSecret(t.Token) || tokens[t.Token] {
			return fmt.Errorf("tenant %d: invalid or repeated relay token", i+1)
		}
		tokens[t.Token] = true
		for _, addr := range []string{t.Public, t.Control} {
			host, port, err := net.SplitHostPort(addr)
			n, bad := strconv.ParseUint(port, 10, 16)
			if err != nil || host == "" || bad != nil || n == 0 {
				return fmt.Errorf("tenant %d: invalid relay address", i+1)
			}
			if ports[n] {
				return fmt.Errorf("tenant %d: repeated relay port %d", i+1, n)
			}
			ports[n] = true
		}
	}
	return nil
}

// Serve is the fixed-membership version of NewLive.
func Serve(ctx context.Context, bind string, tenants []Tenant, cert tls.Certificate, ready func()) error {
	if len(tenants) == 0 {
		return errors.New("no relay tenants configured")
	}
	pool, err := NewLive(ctx, bind, cert, tenants, relay.Options{})
	if err != nil {
		return err
	}
	defer pool.Close()
	if ready != nil && ctx.Err() == nil {
		ready()
	}
	return <-pool.Done()
}

// Live runs an independent listener pair for each drive. A failed new bind
// leaves the existing drives running. Loss of a running listener is fatal.
type Live struct {
	ctx     context.Context
	cancel  context.CancelCauseFunc
	bind    string
	tls     *tls.Config
	options relay.Options
	mu      sync.Mutex
	active  map[string]*pair
	pending map[string]Tenant // assigned drives whose ports were busy at startup
	done    chan error
	closed  chan struct{}
}

type pair struct {
	tenant          Tenant
	public, control net.Listener
	stop            context.CancelFunc
	stopped         chan struct{}
	started         time.Time
}

// NewLive binds all ports before any relay starts. A fresh service may start
// with no tenants and call Add after enrollment.
func NewLive(ctx context.Context, bind string, cert tls.Certificate, tenants []Tenant, options relay.Options) (*Live, error) {
	return newLive(ctx, bind, cert, tenants, options, false)
}

// NewResilient is NewLive for a hosted service, where one busy port must not
// keep every other drive offline. A drive whose ports are in use stays assigned
// and is retried until it starts or is removed. Invalid configuration and any
// other bind error still fail. Add never defers a busy pair.
func NewResilient(ctx context.Context, bind string, cert tls.Certificate, tenants []Tenant, options relay.Options) (*Live, error) {
	// A relay reports a bad limit only once it runs, which a busy pair may not
	// do until much later. That error would then stop every other drive.
	if options.MaxConnections < 0 || options.MaxConnections > relay.MaxConnectionsLimit {
		return nil, errors.New("invalid relay connection limit")
	}
	return newLive(ctx, bind, cert, tenants, options, true)
}

func newLive(ctx context.Context, bind string, cert tls.Certificate, tenants []Tenant, options relay.Options, deferBusy bool) (*Live, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if options.BytesPerSecond < 0 {
		return nil, errors.New("relay bandwidth cannot be negative")
	}
	if bind != "" {
		if _, err := netip.ParseAddr(bind); err != nil {
			return nil, errors.New("relay bind must be an IP address")
		}
	}
	if len(cert.Certificate) == 0 || cert.PrivateKey == nil {
		return nil, errors.New("missing relay TLS certificate or key")
	}
	if len(tenants) > 0 {
		if err := validate(tenants); err != nil {
			return nil, err
		}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	l := &Live{
		ctx: ctx, cancel: cancel, bind: bind,
		tls:     &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		options: options, active: make(map[string]*pair), pending: make(map[string]Tenant),
		done: make(chan error, 1), closed: make(chan struct{}),
	}
	for _, t := range tenants {
		p, err := l.listen(t)
		if deferBusy && PortBusy(err) {
			l.pending[t.Public] = t
			continue
		}
		if err != nil {
			cancel(nil)
			for _, bound := range l.active {
				bound.public.Close()
				bound.control.Close()
			}
			return nil, err
		}
		l.active[t.Public] = p
	}
	for _, p := range l.active {
		l.start(p)
	}
	var retrying sync.WaitGroup
	if len(l.pending) > 0 {
		retrying.Go(l.retry)
	}
	go func() {
		<-ctx.Done()
		retrying.Wait()
		l.mu.Lock()
		for _, p := range l.active {
			<-p.stopped
		}
		l.mu.Unlock()
		err := context.Cause(ctx)
		if err == context.Canceled || err == context.DeadlineExceeded {
			err = nil
		}
		l.done <- err
		close(l.done)
		close(l.closed)
	}()
	return l, nil
}

// PortBusy reports whether another socket holds the port. Windows also uses
// WSAEACCES for ports held exclusively or reserved by the system.
func PortBusy(err error) bool {
	const wsaAccess, wsaAddrInUse = syscall.Errno(10013), syscall.Errno(10048)
	return errors.Is(err, syscall.EADDRINUSE) ||
		runtime.GOOS == "windows" && (errors.Is(err, wsaAccess) || errors.Is(err, wsaAddrInUse))
}

// retry runs until every pending drive has started or been removed.
func (l *Live) retry() {
	for delay := firstRetry; ; delay = min(2*delay, maxRetry) {
		select {
		case <-l.ctx.Done():
			return
		case <-time.After(delay):
		}
		if l.retryPending() == 0 {
			return
		}
	}
}

// retryPending tries each pending drive once and returns how many remain. It
// releases the lock between drives so Add and Remove need not wait for them all.
func (l *Live) retryPending() int {
	l.mu.Lock()
	tenants := slices.Collect(maps.Values(l.pending))
	l.mu.Unlock()
	for _, t := range tenants {
		l.mu.Lock()
		// The operator may have removed it since the snapshot.
		if _, ok := l.pending[t.Public]; ok {
			// Any error, including a temporary lack of sockets, is retried:
			// the other drives are already serving.
			if p, err := l.listen(t); err == nil {
				delete(l.pending, t.Public)
				l.active[t.Public] = p
				l.start(p)
			}
		}
		l.mu.Unlock()
	}
	return l.Unavailable()
}

// Unavailable counts assigned drives that are offline because their ports were
// busy. It is always zero for a pool from NewLive.
func (l *Live) Unavailable() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.pending)
}

// WaitingForPort reports whether a reserved public address is pending retry.
func (l *Live) WaitingForPort(public string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.pending[public]
	return ok
}

// ListeningSince is zero while either port is unavailable. A new listener
// must give the host time to reconnect before an unused slot is reclaimed.
func (l *Live) ListeningSince(public string) time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	if p := l.active[public]; p != nil {
		return p.started
	}
	return time.Time{}
}

func (l *Live) listen(t Tenant) (*pair, error) {
	if err := l.ctx.Err(); err != nil {
		return nil, err
	}
	var lc net.ListenConfig
	bind := func(addr string) (net.Listener, error) {
		_, port, _ := net.SplitHostPort(addr)
		return lc.Listen(l.ctx, "tcp", net.JoinHostPort(l.bind, port))
	}
	public, err := bind(t.Public)
	if err != nil {
		return nil, err
	}
	control, err := bind(t.Control)
	if err != nil {
		public.Close()
		return nil, err
	}
	if err := l.ctx.Err(); err != nil {
		public.Close()
		control.Close()
		return nil, err
	}
	return &pair{tenant: t, public: public, control: tls.NewListener(control, l.tls), stopped: make(chan struct{})}, nil
}

func (l *Live) start(p *pair) {
	ctx, cancel := context.WithCancel(l.ctx)
	p.started = time.Now()
	p.stop = cancel
	go func() {
		defer close(p.stopped)
		defer cancel()
		err := relay.ServeWithOptions(ctx, p.public, p.control, p.tenant.Token, l.options)
		if ctx.Err() == nil {
			if err == nil {
				err = errors.New("relay stopped unexpectedly")
			}
			l.cancel(fmt.Errorf("relay %s: %w", p.tenant.Public, err))
		}
	}()
}

// Add starts one drive without disturbing active connections.
func (l *Live) Add(t Tenant) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.ctx.Err(); err != nil {
		return err
	}
	all := slices.AppendSeq(make([]Tenant, 0, len(l.active)+len(l.pending)+1), maps.Values(l.pending))
	for _, p := range l.active {
		all = append(all, p.tenant)
	}
	if err := validate(append(all, t)); err != nil {
		return err
	}
	p, err := l.listen(t)
	if err != nil {
		return err
	}
	l.active[t.Public] = p
	l.start(p)
	return nil
}

// Remove closes the specified drive's connections and releases its ports
// before returning, so another tenant can immediately reuse them. Removing an
// unavailable drive ends its retries and frees the assignment.
func (l *Live) Remove(public string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.ctx.Err(); err != nil {
		return err
	}
	if _, ok := l.pending[public]; ok {
		delete(l.pending, public)
		return nil
	}
	p, ok := l.active[public]
	if !ok {
		return fmt.Errorf("no relay at %s", public)
	}
	p.stop()
	<-p.stopped
	delete(l.active, public)
	return nil
}

// Done receives the first fatal error, or nil on normal shutdown, after every
// relay has released its connections.
func (l *Live) Done() <-chan error { return l.done }

// Close stops all tenants and waits for shutdown. It may be called repeatedly.
func (l *Live) Close() error {
	l.cancel(nil)
	<-l.closed
	return nil
}
