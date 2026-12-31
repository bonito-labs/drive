package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bonito-labs/drive/internal/api"
)

const (
	maxRequest  = 32 << 20
	maxSessions = 10_000
	idleLong    = 24 * time.Hour // a session with an id
	idleShort   = time.Hour      // one that is only guessed
	idHeader    = "Mcp-Session-Id"
)

// Handler serves agents over streamable HTTP. open checks the request's token
// and is asked again for every request, so nothing outlives a revoked token.
//
// Newer clients send no session id. Requests without one count as the same
// session while they come from the same token and client with no long pause.
func Handler(open func(*http.Request) (api.Drive, error)) http.Handler {
	h := &handler{open: open, sessions: map[string]*session{}, large: make(chan struct{}, maxLarge), now: time.Now}
	h.mcp = sdk.NewStreamableHTTPHandler(h.server, &sdk.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: maxRequest, PropagateRequestCancellation: true,
		// A proxy or tunnel in front keeps its own Host. Rebound pages have no token.
		DisableLocalhostProtection: true,
		OnRequestSummary: func(ctx context.Context, r sdk.StreamableHTTPRequestSummary) {
			if v, ok := ctx.Value(visitKey{}).(*visit); ok && r.Method == "initialize" {
				v.w.Header().Set(idHeader, v.id)
			}
		},
	})
	return h
}

type handler struct {
	open func(*http.Request) (api.Drive, error)
	mcp  http.Handler
	now  func() time.Time

	large chan struct{} // holds one value for each large request being decoded

	mu       sync.Mutex
	sessions map[string]*session
}

type visitKey struct{}

// visit is one request.
type visit struct {
	w     http.ResponseWriter
	id    string // for a session that starts now
	drive api.Drive
	err   error
	owner string // names the token without holding it
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d, err := h.open(r)
	if api.CodeOf(err) == api.CodeUnauthorized && err != nil {
		refuse(w, err)
		return
	}
	sum := sha256.Sum256([]byte(r.Header.Get("Authorization") + "\x00" + r.Header.Get("Cookie") + "\x00" + r.URL.RawQuery))
	v := &visit{w: w, id: rand.Text(), drive: d, err: err, owner: string(sum[:])}
	r = r.WithContext(context.WithValue(r.Context(), visitKey{}, v))
	if r.Body != nil {
		b := &body{ReadCloser: r.Body, ctx: r.Context(), slots: h.large}
		defer b.done()
		r.Body = b
	}
	h.mcp.ServeHTTP(w, r)
}

func refuse(w http.ResponseWriter, err error) {
	var refused *api.Error
	errors.As(err, &refused)
	w.Header().Set("WWW-Authenticate", "Bearer")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(refused.Status())
	_ = json.NewEncoder(w).Encode(map[string]any{"error": refused})
}

func (h *handler) server(r *http.Request) *sdk.Server {
	v := r.Context().Value(visitKey{}).(*visit)
	readOnly, draft := false, false
	if v.err == nil {
		info, err := v.drive.Info(r.Context())
		if err != nil {
			v.err = err
		}
		readOnly = err == nil && !info.Write
		draft = err == nil && canReview(v.drive, info)
	}
	id := r.Header.Get(idHeader)
	s := newServer(caller{
		near: true,
		open: func(context.Context) (api.Drive, error) { return v.drive, v.err },
		session: func(client string) *session {
			if id != "" {
				return h.session(v.owner+"id"+id, "", idleLong)
			}
			return h.session(v.owner+"as"+client, client, idleShort)
		},
	}, readOnly, draft, slog.New(slog.DiscardHandler))
	s.AddReceivingMiddleware(func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			if p, ok := req.GetParams().(*sdk.InitializeParams); ok && p.ClientInfo != nil {
				h.session(v.owner+"id"+v.id, p.ClientInfo.Name, idleLong)
			}
			return next(ctx, method, req)
		}
	})
	return s
}

// session finds or starts the session with this key. One that was idle for too
// long, or that the server has forgotten, starts over: its agent has to read a
// file again before it can replace it.
func (h *handler) session(key, client string, idle time.Duration) *session {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	s := h.sessions[key]
	if s == nil || now.Sub(s.used) > idle {
		if len(h.sessions) >= maxSessions {
			h.trim(now)
		}
		s = newSession("", client)
		h.sessions[key] = s
	}
	s.used = now
	return s
}

// trim drops the idle sessions, and the oldest one if that is not enough.
func (h *handler) trim(now time.Time) {
	oldest := ""
	for key, s := range h.sessions {
		if now.Sub(s.used) > idleShort {
			delete(h.sessions, key)
		} else if oldest == "" || s.used.Before(h.sessions[oldest].used) {
			oldest = key
		}
	}
	if len(h.sessions) >= maxSessions {
		delete(h.sessions, oldest)
	}
}
