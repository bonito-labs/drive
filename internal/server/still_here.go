package server

import (
	"maps"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// stillHereEvery is less than the minute that a client waits in silence, and
// long enough that a proxy nobody told the server of rarely sees it.
var stillHereEvery = 40 * time.Second

// stillHere tells a client that asked for it that a long change is still being
// made, until the answer starts. Headers wait here, because the handler sets
// them while say may be writing.
type stillHere struct {
	http.ResponseWriter
	header http.Header
	timer  *time.Timer

	mu       sync.Mutex
	answered bool
}

// quietThroughProxies sends no 102 through a proxy, as far as the server knows
// of it. nginx with proxy_http_version 1.1 takes the first one for the answer
// and never passes on the real one.
func (s *Server) quietThroughProxies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.proxied(r) {
			r.Header.Del(api.WaitHeader)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) proxied(r *http.Request) bool {
	proxied := s.behindProxy.Load()
	for _, name := range []string{"X-Forwarded-For", "X-Forwarded-Proto", "Forwarded", "Via"} {
		proxied = proxied || r.Header.Get(name) != ""
	}
	return proxied
}

// plainOnThisComputer sends nothing compressed to a program on this computer,
// where that takes longer than it saves. An SSH tunnel looks the same from here.
func (s *Server) plainOnThisComputer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if loopback(peer(r)) && loopback((&url.URL{Host: r.Host}).Hostname()) && !s.proxied(r) {
			r.Header.Del("Accept-Encoding")
		}
		next.ServeHTTP(w, r)
	})
}

func newStillHere(w http.ResponseWriter) *stillHere {
	s := &stillHere{ResponseWriter: w, header: w.Header().Clone()}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.timer = time.AfterFunc(stillHereEvery, s.say)
	return s
}

func (s *stillHere) say() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.answered {
		s.ResponseWriter.WriteHeader(http.StatusProcessing)
		s.timer.Reset(stillHereEvery)
	}
}

// answer ends the waiting. Without a status net/http picks it.
func (s *stillHere) answer(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.answered {
		return
	}
	s.answered = true
	s.timer.Stop()
	clear(s.ResponseWriter.Header())
	maps.Copy(s.ResponseWriter.Header(), s.header)
	if status != 0 {
		s.ResponseWriter.WriteHeader(status)
	}
}

func (s *stillHere) Header() http.Header { return s.header }

func (s *stillHere) WriteHeader(status int) { s.answer(status) }

func (s *stillHere) Write(b []byte) (int, error) {
	s.answer(http.StatusOK)
	return s.ResponseWriter.Write(b)
}

func (s *stillHere) FlushError() error {
	s.answer(http.StatusOK)
	return http.NewResponseController(s.ResponseWriter).Flush()
}

func (s *stillHere) Unwrap() http.ResponseWriter { return s.ResponseWriter }
