package server

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/bonito-labs/drive/internal/api"
)

// Browser authorization is optional. Existing clients with a Bonito token
// keep working on the same endpoint, including on local servers.
func (s *Server) mcpRoutes(mux *http.ServeMux, b storeBackend) {
	if len(s.cfg.MCPRedirects) == 0 {
		mux.Handle("/mcp", s.cfg.MCP(func(r *http.Request) (api.Drive, error) { return openMCP(b, r) }))
		return
	}
	o := &mcpAuthorization{server: s, store: b}
	mcp := s.cfg.MCP(func(r *http.Request) (api.Drive, error) {
		if origin := s.publicOrigin(r); origin != "" {
			return openMCP(mcpResource{b, origin + "/mcp"}, r)
		}
		return openMCP(b, r)
	})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if origin := s.publicOrigin(r); origin != "" {
			w = &resourceChallenge{w, origin}
		}
		mcp.ServeHTTP(w, r)
	})
	o.route(mux, "GET /.well-known/oauth-protected-resource/mcp", o.resource)
	o.route(mux, "GET /.well-known/oauth-protected-resource", o.resource)
	o.route(mux, "GET /.well-known/oauth-authorization-server", o.metadata)
	o.route(mux, "POST /oauth/register", o.register)
	o.route(mux, "GET /oauth/authorize", o.authorize)
	o.route(mux, "GET /oauth/request", o.request)
	o.route(mux, "POST /oauth/decision", o.decide)
	o.route(mux, "POST /oauth/token", o.exchange)
}

type mcpResource struct {
	storeBackend
	resource string
}

func (b mcpResource) Account(secret, session string) (api.Account, error) {
	a, err := b.Store.MCPAccount(secret, session, b.resource)
	if err != nil {
		return nil, err
	}
	return agentAccount{a, b.live}, nil
}

type resourceChallenge struct {
	http.ResponseWriter
	origin string
}

func (w *resourceChallenge) WriteHeader(status int) {
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+w.origin+`/.well-known/oauth-protected-resource/mcp"`)
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *resourceChallenge) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *resourceChallenge) Flush()                      { _ = http.NewResponseController(w.ResponseWriter).Flush() }

type mcpAuthorization struct {
	server   *Server
	store    storeBackend
	limit    limiter
	requests pending[authorizationRequest]
	codes    pending[authorizationCode]
}

func (o *mcpAuthorization) route(mux *http.ServeMux, pattern string, handler func(http.ResponseWriter, *http.Request, string)) {
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		origin := o.server.publicOrigin(r)
		if origin == "" {
			http.NotFound(w, r)
			return
		}
		if err := o.server.signInLimit(&o.limit, w, r); err != nil {
			writeError(w, r, err)
			return
		}
		handler(w, patiently(w, r), origin)
	})
}

func oauthReply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func oauthError(w http.ResponseWriter, code string) {
	oauthReply(w, http.StatusBadRequest, map[string]string{"error": code})
}

const (
	readScope  = "drive:read"
	writeScope = "drive:write"
)

func (o *mcpAuthorization) resource(w http.ResponseWriter, r *http.Request, origin string) {
	oauthReply(w, http.StatusOK, map[string]any{
		"resource":                 origin + "/mcp",
		"authorization_servers":    []string{origin},
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         []string{readScope, writeScope},
	})
}

func (o *mcpAuthorization) metadata(w http.ResponseWriter, r *http.Request, origin string) {
	oauthReply(w, http.StatusOK, map[string]any{
		"issuer":                                origin,
		"authorization_endpoint":                origin + "/oauth/authorize",
		"registration_endpoint":                 origin + "/oauth/register",
		"token_endpoint":                        origin + "/oauth/token",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"code_challenge_methods_supported":      []string{"S256"},
		"scopes_supported":                      []string{readScope, writeScope},
	})
}

func oauthForm(w http.ResponseWriter, r *http.Request, kind string) bool {
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != kind || r.ContentLength > maxSignIn || r.URL.RawQuery != "" {
		oauthError(w, "invalid_request")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSignIn)
	return true
}

// Each public client is identified by its callback. The operator explicitly
// allows the destinations. Only a numeric loopback callback can vary its
// port, and only if its configured URL omits that port (RFC 8252).
func parseMCPRedirect(raw string, configured bool) (*url.URL, error) {
	bad := errors.New("BONITO_MCP_OAUTH_REDIRECTS needs exact HTTPS or numeric HTTP loopback callback URLs without credentials, queries or fragments")
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || len(raw) > 1024 ||
		strings.IndexFunc(raw, unicode.IsSpace) >= 0 || strings.ContainsAny(raw, "?#\\%") ||
		u.String() != raw || u.Path == "" || strings.HasSuffix(u.Host, ":") {
		return nil, bad
	}
	// A final slash can be part of a registered path. Keep it when comparing
	// callbacks and avoid paths browsers would resolve to another address.
	if strings.Contains(u.Path, "//") || (u.Path != "/" && path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/")) {
		return nil, bad
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return nil, bad
		}
	}
	switch u.Scheme {
	case "https":
	case "http":
		if (u.Hostname() != "127.0.0.1" && u.Hostname() != "::1") || (!configured && u.Port() == "") {
			return nil, bad
		}
	default:
		return nil, bad
	}
	return u, nil
}

type mcpClient struct {
	id, name, redirect string
}

func (o *mcpAuthorization) client(raw string) (mcpClient, bool) {
	u, err := parseMCPRedirect(raw, false)
	if err != nil {
		return mcpClient{}, false
	}
	callback := raw
	if u.Scheme == "http" && !slices.Contains(o.server.cfg.MCPRedirects, raw) {
		withoutPort := *u
		withoutPort.Host = u.Hostname()
		if u.Hostname() == "::1" {
			withoutPort.Host = "[::1]"
		}
		callback = withoutPort.String()
	}
	if !slices.Contains(o.server.cfg.MCPRedirects, callback) {
		return mcpClient{}, false
	}
	// There is no client secret and no client-controlled display name.
	// Stable IDs avoid retaining an unbounded database of registrations.
	id := sha256.Sum256([]byte(callback))
	name := u.Host
	if u.Scheme == "http" {
		name = "Local MCP client (" + u.Host + ")"
	} else if len(name) > 100 {
		// The token label is limited to 100 characters. Keep the domain
		// suffix visible and show the full callback on the consent page.
		name = "…" + name[len(name)-99:]
	}
	return mcpClient{"bonito_" + base64.RawURLEncoding.EncodeToString(id[:]), name, raw}, true
}

func (o *mcpAuthorization) register(w http.ResponseWriter, r *http.Request, origin string) {
	if !oauthForm(w, r, "application/json") {
		return
	}
	var input struct {
		Redirects []string `json:"redirect_uris"`
		Auth      string   `json:"token_endpoint_auth_method"`
		Grants    []string `json:"grant_types"`
		Responses []string `json:"response_types"`
	}
	if err := decode(w, r, maxSignIn, &input); err != nil || (input.Auth != "" && input.Auth != "none") ||
		(len(input.Grants) > 0 && !slices.Contains(input.Grants, "authorization_code")) ||
		(len(input.Responses) > 0 && !slices.Contains(input.Responses, "code")) {
		oauthError(w, "invalid_client_metadata")
		return
	}
	if len(input.Redirects) != 1 {
		oauthError(w, "invalid_redirect_uri")
		return
	}
	c, ok := o.client(input.Redirects[0])
	if !ok {
		oauthError(w, "invalid_redirect_uri")
		return
	}
	oauthReply(w, http.StatusCreated, map[string]any{
		"client_id": c.id, "client_name": c.name, "redirect_uris": input.Redirects,
		"token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code"}, "response_types": []string{"code"},
	})
}
