// Package relaypool runs independent Bonito relays on one machine.
package relaypool

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"

	"github.com/bonito-labs/drive/internal/relay"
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

// Serve listens on bind (an IP address, or empty for all interfaces).
// All ports must be available before any tenant starts accepting clients.
// The first listener failure shuts down the entire pool.
func Serve(ctx context.Context, bind string, tenants []Tenant, cert tls.Certificate, ready func()) error {
	if bind != "" {
		if _, err := netip.ParseAddr(bind); err != nil {
			return errors.New("relay bind must be an IP address")
		}
	}
	if len(cert.Certificate) == 0 || cert.PrivateKey == nil {
		return errors.New("missing relay TLS certificate or key")
	}
	if err := validate(tenants); err != nil {
		return err
	}
	cfg := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var lc net.ListenConfig
	listen := func(addr string) (net.Listener, error) {
		_, port, _ := net.SplitHostPort(addr)
		return lc.Listen(ctx, "tcp", net.JoinHostPort(bind, port))
	}
	type pair struct {
		public, control net.Listener
		token           string
	}
	pairs := make([]pair, 0, len(tenants))
	for _, t := range tenants {
		public, err := listen(t.Public)
		if err != nil {
			return err
		}
		defer public.Close()
		control, err := listen(t.Control)
		if err != nil {
			return err
		}
		defer control.Close()
		pairs = append(pairs, pair{public, tls.NewListener(control, cfg), t.Token})
	}
	if ctx.Err() != nil {
		return nil
	}
	done := make(chan error, len(pairs))
	for _, p := range pairs {
		go func() {
			done <- relay.Serve(ctx, p.public, p.control, p.token)
		}()
	}
	if ready != nil {
		ready()
	}
	err := <-done
	cancel()
	for range len(pairs) - 1 {
		<-done
	}
	return err
}
