package server

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/privatefile"
	"github.com/bonito-labs/drive/internal/relay"
	"github.com/bonito-labs/drive/internal/relayhost"
)

// RelayConfig is a private file copied once from the relay to the drive host.
type RelayConfig struct {
	Public  string `json:"public"`
	Control string `json:"control"`
	Pin     string `json:"pin"`
	Token   string `json:"token"`
}

func (r RelayConfig) validate() error {
	for _, address := range []string{r.Public, r.Control} {
		host, port, err := net.SplitHostPort(address)
		n, bad := strconv.ParseUint(port, 10, 16)
		if err != nil || bad != nil || n == 0 {
			return errors.New("invalid relay address or port")
		}
		ip, err := netip.ParseAddr(host)
		if err == nil {
			if ip.Zone() != "" || ip.IsUnspecified() {
				return errors.New("use a reachable relay address")
			}
		} else if name, err := CleanDomain(host); err != nil || name != host {
			return errors.New("use a relay DNS name or IP address")
		}
	}
	// Fingerprint encodes 256 bits in lowercase base32. Only one bit
	// remains for the last character, so it must be a or q.
	if len(r.Pin) != 52 || strings.Trim(r.Pin, "abcdefghijklmnopqrstuvwxyz234567") != "" || !strings.ContainsAny(r.Pin[51:], "aq") {
		return errors.New("invalid relay certificate fingerprint")
	}
	if r.Public == r.Control || len(r.Token) < 26 || !relay.ValidSecret(r.Token) {
		return errors.New("invalid relay configuration")
	}
	return nil
}

func ReadRelay(path string) (*RelayConfig, error) {
	if path == "" {
		return nil, nil
	}
	if err := privatefile.CheckFile(path); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg RelayConfig
	if json.Unmarshal(raw, &cfg) != nil {
		return nil, errors.New("invalid relay configuration file")
	}
	return &cfg, cfg.validate()
}

// RunRelay uses its own certificate, separate from the drive's persistent identity.
func RunRelay(ctx context.Context, dir, public, control string, ready func(string)) error {
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		if err := privatefile.Mkdir(dir); err != nil {
			return err
		}
	}
	if err := privatefile.CheckCache(dir); err != nil {
		return err
	}
	cert, pin, err := RelayIdentity(dir)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "relay.json")
	cfg := RelayConfig{public, control, pin, rand.Text()}
	if err := cfg.validate(); err != nil {
		return err
	}
	create := false
	if old, err := ReadRelay(path); err == nil {
		if old.Public != public || old.Control != control || old.Pin != cfg.Pin {
			return errors.New("relay address or identity changed; use a new relay directory")
		}
		cfg = *old
	} else if errors.Is(err, os.ErrNotExist) {
		create = true
	} else {
		return err
	}
	bind := func(addr string) string {
		host, port, _ := net.SplitHostPort(addr)
		if loopback(host) {
			return addr
		}
		return ":" + port
	}
	clients, err := net.Listen("tcp", bind(public))
	if err != nil {
		return err
	}
	defer clients.Close()
	hosts, err := tls.Listen("tcp", bind(control), &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	if err != nil {
		return err
	}
	defer hosts.Close()
	// A failed first bind must leave the operator free to choose other ports.
	if create {
		data, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		if err := writeSecret(path, data); err != nil {
			return err
		}
	}
	ready(path)
	return relay.Serve(ctx, clients, hosts, cfg.Token)
}

// Deliver incoming streams directly to net/http. No second local port or
// arbitrary forwarding destination is exposed.
type relayListener struct {
	ctx       context.Context
	cancel    context.CancelFunc
	streams   chan net.Conn
	connected bool // guarded by network.mu
}

// RelayConnected distinguishes successful registration from sharing enabled
// while the relay is offline or the first connection is still pending.
func (s *Server) RelayConnected() bool {
	s.net.mu.Lock()
	defer s.net.mu.Unlock()
	return s.net.relay != nil && s.net.relay.connected
}

func (s *Server) RelayPending() bool {
	s.net.mu.Lock()
	defer s.net.mu.Unlock()
	return s.net.relay != nil && !s.net.relay.connected
}

func (n *network) stopRelayLocked() {
	if n.relay != nil {
		n.relay.cancel()
		n.relay = nil
	}
}

func (l *relayListener) Close() error   { l.cancel(); return nil }
func (l *relayListener) Addr() net.Addr { return &net.TCPAddr{} }
func (l *relayListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.streams:
		return c, nil
	case <-l.ctx.Done():
		return nil, net.ErrClosed
	}
}
func (l *relayListener) deliver(ctx context.Context, c net.Conn) error {
	select {
	case l.streams <- c:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) startRelayLocked(ctx context.Context, cert tls.Certificate, pin string) error {
	cfg := s.net.opt.Relay
	if err := cfg.validate(); err != nil {
		return err
	}
	// A share request's context ends as soon as the HTTP response is sent.
	l := &relayListener{streams: make(chan net.Conn)}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	// A nearby healthy relay should be ready for an immediate invite. Give
	// the initial dial a short head start, but never wait on the full network
	// timeout before serving local requests. Status is serialized by Run.
	initial := make(chan bool, 1)
	first := true
	status := func(connected bool) {
		if first {
			first = false
			initial <- connected
		}
		s.net.mu.Lock()
		defer s.net.mu.Unlock()
		if s.net.relay == l {
			l.connected = connected
			s.refreshPlaceLocked()
		}
	}
	done := make(chan error, 1)
	go func() {
		done <- relayhost.Run(l.ctx, relayhost.Config{
			Relay: cfg.Control, Token: cfg.Token, TLSConfig: client.PinnedTLS(cfg.Pin),
			RetryInitial: true, Status: status, Accept: l.deliver,
		})
		l.Close()
	}()
	select {
	case <-ctx.Done():
		l.Close()
		return ctx.Err()
	case err := <-done:
		return fmt.Errorf("relay registration: %w", err)
	case l.connected = <-initial:
	case <-time.After(500 * time.Millisecond):
	}
	h := newHTTP(s)
	h.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	s.net.lan, s.net.relay, s.net.fingerprint = h, l, pin
	go func() { defer l.Close(); _ = h.ServeTLS(l, "", "") }()
	return nil
}

// RelayIdentity loads the persistent TLS identity for drive registrations.
func RelayIdentity(dir string) (tls.Certificate, string, error) {
	identity := filepath.Join(dir, "identity")
	if _, err := os.Lstat(identity); errors.Is(err, os.ErrNotExist) {
		if err := privatefile.Mkdir(identity); err != nil {
			return tls.Certificate{}, "", err
		}
	}
	if err := privatefile.CheckCache(identity); err != nil {
		return tls.Certificate{}, "", err
	}
	cert, err := certificate(identity)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return tls.Certificate{}, "", err
	}
	return cert, client.Fingerprint(leaf), nil
}
