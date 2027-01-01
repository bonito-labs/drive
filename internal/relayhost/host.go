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
	Relay        string // control listener, host:port
	Token        string
	TLSConfig    *tls.Config // authenticates the relay before sending Token
	Ready        func()      // called once after the first successful registration
	RetryInitial bool        // keep trying if the relay is unavailable at startup
	// Status reports the result of the first attempt and subsequent changes
	// in availability. Calls are serialized across the standby pool.
	Status func(connected bool)
	// Accept hands an incoming stream to Bonito's TLS listener. On a nil
	// return that listener owns the connection, including its shutdown.
	Accept func(context.Context, net.Conn) error
}

const (
	waiting      = 6
	initialDelay = 250 * time.Millisecond
)

func pause(ctx context.Context, delay *time.Duration) bool {
	d := *delay
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d/2 + rand.N(d/2)):
		*delay = min(10*time.Second, 2*d)
		return true
	}
}

// Run establishes one registration before starting all the standby workers.
// Once started, it recovers from interrupted connections until ctx is canceled.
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
		if !cfg.RetryInitial {
			return fmt.Errorf("connect to relay: %w", err)
		}
		if cfg.Status != nil {
			cfg.Status(false)
		}
		delay := initialDelay
		for err != nil {
			if !pause(ctx, &delay) {
				return ctx.Err()
			}
			first, err = cfg.register(ctx)
		}
	}
	if err := ctx.Err(); err != nil {
		first.Close()
		return err
	}
	pool := &standbys{healthy: 1, status: cfg.Status}
	if cfg.Status != nil {
		cfg.Status(true)
	}
	if cfg.Ready != nil {
		cfg.Ready()
	}
	var wg sync.WaitGroup
	for range waiting - 1 {
		wg.Go(func() { cfg.wait(ctx, nil, pool) })
	}
	cfg.wait(ctx, first, pool)
	wg.Wait()
	return ctx.Err()
}

type standbys struct {
	mu      sync.Mutex
	healthy int
	status  func(bool)
}

// A handoff isn't an outage. A worker stays healthy while replenishing its
// standby, until either the stream breaks or its next registration fails.
func (p *standbys) change(healthy *bool, next bool) {
	if *healthy == next {
		return
	}
	*healthy = next
	p.mu.Lock()
	defer p.mu.Unlock()
	was := p.healthy > 0
	if next {
		p.healthy++
	} else {
		p.healthy--
	}
	if now := p.healthy > 0; p.status != nil && now != was {
		p.status(now)
	}
}

// Keep one standby connection. Replenish it immediately after a handoff,
// but space out failures, including a relay closing just after READY.
func (cfg Config) wait(ctx context.Context, c net.Conn, pool *standbys) {
	healthy := c != nil
	defer pool.change(&healthy, false)
	delay := initialDelay
	for {
		if c == nil {
			if ctx.Err() != nil {
				return
			}
			c, _ = cfg.register(ctx)
		}
		if c != nil {
			pool.change(&healthy, true)
			standby := c
			stop := context.AfterFunc(ctx, func() { standby.Close() })
			err := expect(c, "START\n")
			if stop() && err == nil && ctx.Err() == nil && cfg.Accept(ctx, c) == nil {
				c = nil
				delay = initialDelay
				continue
			}
			c.Close()
			c = nil
		}
		pool.change(&healthy, false)
		if !pause(ctx, &delay) {
			return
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
