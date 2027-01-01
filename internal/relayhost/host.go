// Package relayhost connects a local Bonito HTTPS listener to a private relay.
// The public client's TLS session terminates at Bonito, not at the relay.
package relayhost

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/relay"
)

type Config struct {
	Relay     string // control listener, host:port
	Token     string
	TLSConfig *tls.Config // authenticates the relay before sending Token
	Ready     func()      // called once after the first successful registration
	// Accept hands an incoming stream to Bonito's TLS listener. On a nil
	// return that listener owns the connection, including its shutdown.
	Accept func(context.Context, net.Conn) error
}

const waiting = 6

// Run registers the first connection synchronously so that a bad address,
// certificate or token is reported to the caller. After startup it recovers
// from interrupted connections until ctx is canceled.
func Run(ctx context.Context, cfg Config) error {
	if cfg.Accept == nil {
		return errors.New("missing relay stream handler")
	}
	if !relay.ValidSecret(cfg.Token) {
		return errors.New("invalid relay token")
	}
	if c := cfg.TLSConfig; c != nil && c.InsecureSkipVerify && c.VerifyConnection == nil && c.VerifyPeerCertificate == nil {
		return errors.New("relay TLS requires certificate verification")
	}
	first, err := cfg.register(ctx)
	if err != nil {
		return fmt.Errorf("connect to relay: %w", err)
	}
	if err := ctx.Err(); err != nil {
		first.Close()
		return err
	}
	if cfg.Ready != nil {
		cfg.Ready()
	}
	var wg sync.WaitGroup
	for range waiting - 1 {
		wg.Go(func() { cfg.wait(ctx, nil) })
	}
	cfg.wait(ctx, first)
	wg.Wait()
	return ctx.Err()
}

// Keep one standby connection. Replenish it immediately after a handoff,
// but space out failures, including a relay closing just after READY.
func (cfg Config) wait(ctx context.Context, c net.Conn) {
	const initial = 250 * time.Millisecond
	delay := initial
	for {
		if c == nil {
			if ctx.Err() != nil {
				return
			}
			c, _ = cfg.register(ctx)
		}
		if c != nil {
			standby := c
			stop := context.AfterFunc(ctx, func() { standby.Close() })
			err := expect(c, "START\n")
			if stop() && err == nil && ctx.Err() == nil && cfg.Accept(ctx, c) == nil {
				c = nil
				delay = initial
				continue
			}
			c.Close()
			c = nil
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay/2 + rand.N(delay/2)):
			delay = min(10*time.Second, 2*delay)
		}
	}
}

func (cfg Config) register(ctx context.Context) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	d := tls.Dialer{Config: cfg.TLSConfig}
	c, err := d.DialContext(ctx, "tcp", cfg.Relay)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	c.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { c.SetDeadline(time.Now()) })
	_, err = io.WriteString(c, "BONITO/1 "+cfg.Token+"\n")
	if err == nil && expect(c, "READY\n") != nil {
		err = errors.New("relay did not accept registration")
	}
	stop()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	c.SetDeadline(time.Time{})
	return c, nil
}

// Read exactly one control frame, leaving any coalesced TLS bytes untouched.
func expect(c net.Conn, frame string) error {
	b := make([]byte, len(frame))
	_, err := io.ReadFull(c, b)
	if err != nil {
		return err
	}
	if string(b) != frame {
		return errors.New("unexpected relay response")
	}
	return nil
}
