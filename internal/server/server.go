// Package server is a Bonito server: the HTTP interface of a store, with the
// console and MCP beside it.
package server

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/store"
)

// Config says where the data is and what else to serve.
type Config struct {
	Data      string // folder
	Name      string // shown to people who connect
	Version   string
	SetupCode string         // one-use first-owner browser setup on a new HTTPS server
	Managed   *ManagedConfig // optional sign-in for users of a hosted server
	Bucket    string         // where large blocks go, such as s3://name; in Data if empty
	// Cloud is the log that the data shares with other computers, if it does.
	Cloud *cloud.Link

	Console http.Handler // everything that is not the API; may be nil
	// MCP makes the handler for /mcp. It may be nil.
	MCP func(open func(*http.Request) (api.Drive, error)) http.Handler
	// MCPRedirects opts into browser approval for registered callback destinations.
	MCPRedirects []string
	Log          *slog.Logger
	Now          func() time.Time
}

// Server is an open data folder and the handler that serves it.
type Server struct {
	http.Handler
	Store *store.Store // nil while it follows another server
	place atomic.Pointer[Place]
	net   network
	live  *live
	now   func() time.Time
	// behindProxy makes the address a proxy appended count as the caller's.
	behindProxy atomic.Bool
	setup       *[sha256.Size]byte

	cfg     Config
	id      string
	role    atomic.Pointer[role]
	life    context.Context
	end     context.CancelFunc
	jobs    sync.WaitGroup
	once    sync.Once
	closed  error
	storeMu sync.RWMutex // Store
	placeMu sync.Mutex   // placeFile

	catchMu  sync.Mutex
	catching chan struct{} // up with the other computers, because a person looks; closed after it

	turn      sync.Mutex // one change of role at a time; the fields below
	replica   *store.Replica
	dialing   *worker // of a follower
	receiving *worker // of a move that comes here
	telling   *worker // of a move that the new server has not answered

	copiesMu  sync.Mutex
	copies    map[*copying]bool
	following followState
	joins     limiter
}

// Place is where other computers reach the server.
type Place struct {
	URL         string
	Fingerprint string // of the server's own certificate, when no authority vouches for it
}

// SetPlace changes the address that links from now on lead to.
func (s *Server) SetPlace(p Place) { s.place.Store(&p) }

// Place is the address that links lead to.
func (s *Server) Place() Place { return *s.place.Load() }

// link is an address with a one-use code. The code is in the fragment, which
// browsers do not send, so that it is in no log and link previews cannot spend it.
func (s *Server) link(page, code string) string {
	s.refreshPlace()
	return s.Place().link(page, code)
}

func (p Place) link(page, code string) string {
	link := strings.TrimRight(p.URL, "/") + "/" + page + "#" + code
	if p.Fingerprint != "" {
		link += "." + p.Fingerprint
	}
	return link
}

// New opens the data folder. Close the server when done.
func New(cfg Config) (*Server, error) {
	for _, callback := range cfg.MCPRedirects {
		if _, err := parseMCPRedirect(callback, true); err != nil {
			return nil, err
		}
	}
	cfg.MCPRedirects = append([]string(nil), cfg.MCPRedirects...)
	if cfg.Managed != nil {
		managed := *cfg.Managed
		if err := managed.validate(); err != nil {
			return nil, err
		}
		cfg.Managed = &managed
	}
	s := &Server{cfg: cfg, now: cfg.Now, id: api.NewKey(), copies: map[*copying]bool{}}
	setupErr := s.configureSetup(cfg.SetupCode)
	s.cfg.SetupCode = ""
	if s.now == nil {
		s.now = time.Now
	}
	s.net.data = cfg.Data
	s.live = &live{now: s.now, drives: map[string]map[string]*Working{}, drafts: map[string]string{}}
	s.life, s.end = context.WithCancel(context.Background())
	s.SetPlace(Place{URL: "http://127.0.0.1:7420"})
	s.Handler = exact(http.HandlerFunc(s.dispatch))
	if err := s.open(); err != nil {
		s.end()
		return nil, err
	}
	if setupErr != nil && s.Store != nil {
		// A stale deployment setting must never take an owned drive down.
		if empty, err := s.Store.Empty(s.life); err != nil || empty {
			s.Close()
			if err != nil {
				return nil, err
			}
			return nil, setupErr
		}
		if cfg.Log != nil {
			cfg.Log.Warn("Ignoring invalid browser setup setting on an existing server", "error", setupErr)
		}
	}
	return s, nil
}

// routes is what a server that leads answers with.
func (s *Server) routes(st *store.Store) http.Handler {
	b := storeBackend{st, s.live}
	v1 := serverBackend{b, s}
	mux := http.NewServeMux()
	mux.Handle("/v1/", s.quietThroughProxies(s.plainOnThisComputer(newHandler(v1, s.signInRoutes(v1), s.linkRoutes, steeringRoutes, s.liveRoutes))))
	mux.HandleFunc("/l/{secret}/{name...}", s.openLink)
	s.managedRoutes(mux, st)
	if s.cfg.MCP != nil {
		s.mcpRoutes(mux, b)
	}
	if s.cfg.Console != nil {
		mux.Handle("/", s.cfg.Console)
	}
	s.routeShare(mux, v1)
	s.routeStorage(mux, v1, st)
	return mux
}

// Account is what a token may do, without going through HTTP.
func (s *Server) Account(token string) (api.Account, error) {
	st := s.store()
	if st == nil {
		return nil, api.Errorf(api.CodeUnavailable, "This server holds a copy of another one and serves nobody.")
	}
	return serverBackend{storeBackend{st, s.live}, s}.Account(token, "")
}

// Close ends open streams and finishes the writes already accepted.
func (s *Server) Close() error {
	s.once.Do(func() { s.closed = s.close() })
	return s.closed
}

type storeBackend struct {
	*store.Store
	live *live
}

func (b storeBackend) Account(secret, session string) (api.Account, error) {
	a, err := b.Store.Account(secret, session)
	if err != nil {
		return nil, err
	}
	return agentAccount{a, b.live}, nil
}

// openMCP finds the drive an MCP request is about: the one it names, or the only one there is.
func openMCP(b Backend, r *http.Request) (api.Drive, error) {
	// Only a token: a browser's cookie must not reach MCP.
	a, err := authorize(b, r)
	if err != nil {
		return nil, err
	}
	name := r.URL.Query().Get("drive")
	if name == "" {
		drives, err := a.Drives(r.Context())
		if err != nil {
			return nil, err
		}
		switch len(drives) {
		case 0:
			return nil, api.Errorf(api.CodeNotFound, "This access has no drive. Make one with bonito drive create NAME.")
		case 1:
			name = drives[0].ID
		default:
			list := ""
			for i, d := range drives {
				if i > 0 {
					list += ", "
				}
				list += d.Name
			}
			return nil, api.Errorf(api.CodeInvalid, "There are several drives: %s. Add ?drive=NAME to the address.", list)
		}
	}
	return a.Open(r.Context(), name)
}
