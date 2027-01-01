package relay

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"

	"golang.org/x/time/rate"
)

// Options configures one drive. Each ServeWithOptions call shares one budget
// across all streams and both directions. A zero bandwidth limit means unlimited.
type Options struct {
	MaxConnections int // pending and paired public clients, zero selects DefaultMaxConnections
	BytesPerSecond int64
	Metrics        *Metrics // optional, may be shared across drives
	// OnRegister persists the first authenticated registration for this
	// assignment. It must honor cancellation. An error rejects this attempt
	// before READY and allows a later registration to try again.
	OnRegister func(ctx context.Context, secret string) error
}

// Metrics aggregates all drives without exposing account, address or token
// labels. The zero value is ready to use. Serve only on a monitoring listener.
type Metrics struct {
	active        atomic.Int64
	waiting       atomic.Int64
	streams       atomic.Uint64
	bytes         atomic.Uint64
	registrations atomic.Uint64
	rejected      atomic.Uint64
	timeouts      atomic.Uint64
}

func (m *Metrics) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	metric := func(name, help, kind string, value any) {
		name = "bonito_relay_" + name
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n%s %v\n", name, help, name, kind, name, value)
	}
	metric("active_streams", "Paired client connections.", "gauge", m.active.Load())
	metric("waiting_hosts", "Authenticated registrations awaiting a client.", "gauge", m.waiting.Load())
	metric("streams_total", "Client connections paired with a drive.", "counter", m.streams.Load())
	metric("bytes_total", "Encrypted drive bytes forwarded in both directions.", "counter", m.bytes.Load())
	metric("registrations_total", "Accepted host registrations.", "counter", m.registrations.Load())
	metric("rejections_total", "Connections rejected during registration or at capacity.", "counter", m.rejected.Load())
	metric("pair_timeouts_total", "Clients timed out waiting for a drive.", "counter", m.timeouts.Load())
}

type traffic struct {
	limit *rate.Limiter
	stats *Metrics
}

func newTraffic(o Options) traffic {
	t := traffic{stats: o.Metrics}
	if t.stats == nil {
		t.stats = &Metrics{}
	}
	if o.BytesPerSecond > 0 {
		// Keep bursts small for slow links and bound the size on 32-bit builds.
		burst := int(min(32<<10, max(1, o.BytesPerSecond/10)))
		t.limit = rate.NewLimiter(rate.Limit(o.BytesPerSecond), burst)
	}
	return t
}

type meteredWriter struct {
	ctx context.Context
	dst io.Writer
	traffic
}

func (w meteredWriter) Write(p []byte) (int, error) {
	sent := 0
	for len(p) > 0 {
		n := len(p)
		if w.limit != nil {
			n = min(n, w.limit.Burst())
			if err := w.limit.WaitN(w.ctx, n); err != nil {
				return sent, err
			}
		}
		written, err := w.dst.Write(p[:n])
		w.stats.bytes.Add(uint64(written))
		sent += written
		if err != nil {
			return sent, err
		}
		if written != n {
			return sent, io.ErrShortWrite
		}
		p = p[n:]
	}
	return sent, nil
}
