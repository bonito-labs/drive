package client

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"sync"
	"sync/atomic"
	"time"
)

// silentFor is how long a server may say nothing after it has a request. One
// that still works on a change says so more often, see api.WaitHeader.
var silentFor = time.Minute

// stalledFor is how long a download may bring no byte before it is asked for on
// a new connection. A dial takes at most 10 s, so a link that is slower than this
// could not connect either. A server may need longer for the first byte, when it
// has to get the file from cloud storage, so only the first ask is this short.
var stalledFor = 15 * time.Second

// afterStall is until when a download that just went silent is asked for again.
// A network that is away for less than silentFor does not fail it.
func afterStall() time.Time { return time.Now().Add(silentFor - stalledFor) }

var errStalled = errors.New("no byte arrived for too long")

// wire is a connection that knows when it last brought something. Reading a reply
// can wait for the end of a chunk or a TLS record, or for the turn of other
// replies, for as long as a slow line needs, while bytes keep arriving.
type wire struct {
	net.Conn
	heard atomic.Int64 // since epoch
}

var epoch = time.Now()

func dialWire(ctx context.Context, network, addr string) (net.Conn, error) {
	c, err := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return &wire{Conn: c}, nil
}

func (w *wire) Read(p []byte) (int, error) {
	n, err := w.Conn.Read(p)
	if n > 0 {
		w.heard.Store(int64(time.Since(epoch)))
	}
	return n, err
}

// listening ends a request whose server says nothing for limit.
type listening struct {
	limit time.Duration
	whole bool   // stalledFor holds while the reply is read, too
	renew func() // called before the end, if set
	end   context.CancelFunc

	mu      sync.Mutex
	timer   *time.Timer
	last    time.Time
	wire    *wire // nil if unknown
	shared  bool  // by several replies, so that what it brings may be for others
	over    bool
	stalled bool
}

func (s *listening) on(c net.Conn) {
	shared := false
	if t, ok := c.(*tls.Conn); ok {
		c, shared = t.NetConn(), t.ConnectionState().NegotiatedProtocol == "h2"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.wire, _ = c.(*wire)
	s.shared = shared
}

func (s *listening) heard() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.over {
		s.start()
	}
}

func (s *listening) start() {
	s.last = time.Now()
	if s.timer == nil {
		s.timer = time.AfterFunc(s.limit, s.check)
	} else {
		s.timer.Reset(s.limit)
	}
}

func (s *listening) check() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over {
		return
	}
	quiet := time.Since(s.last)
	left := s.limit - quiet
	if s.whole && s.wire != nil {
		moving := s.limit - (time.Since(epoch) - time.Duration(s.wire.heard.Load()))
		if s.shared {
			moving = min(moving, silentFor-quiet)
		}
		left = max(left, moving)
	}
	if left > 0 {
		s.timer.Reset(left)
		return
	}
	s.over, s.stalled = true, true
	if s.renew != nil {
		s.renew()
	}
	s.end()
}

// stop reports whether the request was ended.
func (s *listening) stop() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timer != nil {
		s.timer.Stop()
	}
	s.over = true
	return s.stalled
}

// patiently waits for the first line of the answer as long as the server is
// still there. http.Transport cannot: its limit ignores what comes before that line.
func patiently(c *http.Client, r *http.Request, s *listening) (*http.Response, error) {
	ctx, cancel := context.WithCancel(r.Context())
	s.end = cancel
	resp, err := c.Do(r.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(got httptrace.GotConnInfo) { s.on(got.Conn) },
		WroteRequest: func(sent httptrace.WroteRequestInfo) {
			if sent.Err == nil { // or it is sent again on another connection
				s.heard()
			}
		},
		Got1xxResponse: func(int, textproto.MIMEHeader) error { s.heard(); return nil },
	})))
	stalled := s.stop()
	if err != nil {
		cancel()
		if stalled {
			err = errStalled
		}
		return nil, err
	}
	body := &endedBody{ReadCloser: resp.Body, end: cancel}
	if s.whole {
		s.limit = stalledFor
		body.s = s
	}
	resp.Body = body
	return resp, nil
}

type endedBody struct {
	io.ReadCloser
	end context.CancelFunc
	s   *listening // nil if the reply may be silent
}

// Read counts only the time that it waits, not what the caller does in between.
func (b *endedBody) Read(p []byte) (int, error) {
	if b.s == nil {
		return b.ReadCloser.Read(p)
	}
	b.s.mu.Lock()
	b.s.over = b.s.stalled
	if !b.s.over {
		b.s.start()
	}
	b.s.mu.Unlock()
	n, err := b.ReadCloser.Read(p)
	if stalled := b.s.stop(); stalled && err != nil && err != io.EOF {
		err = errStalled
	}
	return n, err
}

func (b *endedBody) Close() error {
	defer b.end()
	return b.ReadCloser.Close()
}

// renew makes later requests connect again, because idle connections may be as
// dead as the one that went silent. Requests that run on the old ones go on.
func (t *target) renew(old *http.Client) {
	transport, ok := old.Transport.(*http.Transport)
	if !ok {
		return
	}
	next := *old
	next.Transport = transport.Clone()
	if t.http.CompareAndSwap(old, &next) {
		transport.CloseIdleConnections()
	}
}
