package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"sync"
	"time"
)

// silentFor is how long a server may say nothing after it has a request. One
// that still works on a change says so more often, see api.WaitHeader.
var silentFor = time.Minute

// listening ends a request whose server says nothing for silentFor.
type listening struct {
	mu    sync.Mutex
	timer *time.Timer
	over  bool
	end   context.CancelFunc
}

func (s *listening) heard() {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.over:
	case s.timer == nil:
		s.timer = time.AfterFunc(silentFor, func() {
			if s.stop() {
				s.end()
			}
		})
	default:
		s.timer.Reset(silentFor)
	}
}

// stop reports whether nothing had stopped it before.
func (s *listening) stop() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timer != nil {
		s.timer.Stop()
	}
	first := !s.over
	s.over = true
	return first
}

// patiently waits for the first line of the answer as long as the server is
// still there. http.Transport cannot: its limit ignores what comes before that line.
func patiently(c *http.Client, r *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(r.Context())
	s := &listening{end: cancel}
	resp, err := c.Do(r.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(sent httptrace.WroteRequestInfo) {
			if sent.Err == nil { // or it is sent again on another connection
				s.heard()
			}
		},
		Got1xxResponse: func(int, textproto.MIMEHeader) error { s.heard(); return nil },
	})))
	s.stop()
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = &endedBody{resp.Body, cancel}
	return resp, nil
}

type endedBody struct {
	io.ReadCloser
	end context.CancelFunc
}

func (b *endedBody) Close() error {
	defer b.end()
	return b.ReadCloser.Close()
}
