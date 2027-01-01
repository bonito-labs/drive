package server

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/store"
)

// ManagedConfig identifies a confidential OIDC client registered by the
// operator. The identity provider decides who can use that client.
type ManagedConfig struct {
	Issuer, ClientID, ClientSecret string
	Provider                       string // label in the console
	MaxAccounts                    int    // zero allows returning accounts only

	transport http.RoundTripper // for testing with a private certificate authority
}

func httpsEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil &&
		!strings.ContainsAny(raw, "#\\") && strings.IndexFunc(raw, unicode.IsSpace) < 0
}

func (c *ManagedConfig) validate() error {
	if !httpsEndpoint(c.Issuer) || strings.Contains(c.Issuer, "?") {
		return errors.New("BONITO_OIDC_ISSUER must be the HTTPS issuer URL without a query or fragment")
	}
	if strings.TrimSpace(c.ClientID) == "" || strings.TrimSpace(c.ClientSecret) == "" {
		return errors.New("managed sign-in requires BONITO_OIDC_CLIENT_ID and BONITO_OIDC_CLIENT_SECRET")
	}
	if c.MaxAccounts < 0 {
		return errors.New("BONITO_MANAGED_MAX_ACCOUNTS cannot be negative")
	}
	c.Provider = strings.TrimSpace(c.Provider)
	if c.Provider == "" {
		c.Provider = "your organization"
	}
	if len(c.Provider) > 80 || strings.IndexFunc(c.Provider, unicode.IsControl) >= 0 {
		return errors.New("BONITO_OIDC_PROVIDER must be a short label for the sign-in button")
	}
	return nil
}

const (
	loginAge      = 10 * time.Minute
	loginCookie   = "__Host-bonito-login"
	loginCallback = "/signin/managed/callback"
)

// A pending authorization lasts only in the process that started it. Losing
// it on a restart requires a fresh sign-in, never a new managed account.
type pending[T any] struct {
	mu    sync.Mutex
	items map[string]pendingItem[T]
}

type pendingItem[T any] struct {
	value T
	end   time.Time
}

func (p *pending[T]) add(value T, now time.Time, ttl time.Duration) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.items == nil {
		p.items = make(map[string]pendingItem[T])
	}
	for id, item := range p.items {
		if !now.Before(item.end) {
			delete(p.items, id)
		}
	}
	if len(p.items) >= 1024 {
		return ""
	}
	key := rand.Text()
	p.items[key] = pendingItem[T]{value, now.Add(ttl)}
	return key
}

func (p *pending[T]) find(key string, now time.Time, take bool, valid func(T) bool) (T, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	item, ok := p.items[key]
	if !ok || !now.Before(item.end) || (valid != nil && !valid(item.value)) {
		var zero T
		return zero, false
	}
	if take {
		delete(p.items, key)
	}
	return item.value, true
}

// The configured public origin is the only source of callback URLs. Ignore
// alternate hostnames and plain HTTP even if someone knows a pending state.
func (s *Server) publicOrigin(r *http.Request) string {
	host := s.setupHost()
	if host == "" || !overTLS(r) || !strings.EqualFold(httpsHost(r.Host), host) {
		return ""
	}
	// Browsers use lowercase domain names in location.origin and the MCP
	// resource must match the URL supplied by the client byte for byte.
	return "https://" + strings.ToLower(host)
}

func (s *Server) signInLimit(l *limiter, w http.ResponseWriter, r *http.Request) error {
	if wait := l.wait(subnet(s.client(r)), s.now()); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(1+int(wait/time.Second)))
		return api.Errorf(api.CodeRateLimited, "Too many sign-in attempts. Wait a moment and try again.")
	}
	return nil
}

type loginProvider struct {
	oauth  oauth2.Config
	verify *oidc.IDTokenVerifier
}

type loginAttempt struct {
	provider                 *loginProvider
	binding, verifier, nonce string
}

type managedLogin struct {
	cfg           ManagedConfig
	client        *http.Client
	attempts      pending[loginAttempt]
	limit         limiter
	mu            sync.Mutex
	provider      *loginProvider
	nextDiscovery time.Time
}

func (s *Server) managedRoutes(mux *http.ServeMux, st *store.Store) {
	if s.cfg.Managed == nil {
		mux.HandleFunc("GET /signin/managed", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			_ = reply(w, map[string]bool{"available": false}, nil)
		})
		return
	}
	m := &managedLogin{cfg: *s.cfg.Managed, client: &http.Client{
		Timeout:       10 * time.Second,
		Transport:     s.cfg.Managed.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	available := func(r *http.Request) bool {
		if s.publicOrigin(r) == "" {
			return false
		}
		empty, err := st.Empty(r.Context())
		if err != nil || empty {
			return false
		}
		waiting, err := st.BrowserSetupPending(r.Context())
		return err == nil && !waiting
	}
	mux.HandleFunc("GET /signin/managed", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		status := map[string]any{"available": false}
		if available(r) {
			status["available"], status["provider"], status["signup"] = true, m.cfg.Provider, m.cfg.MaxAccounts > 0
		}
		_ = reply(w, status, nil)
	})
	mux.HandleFunc("POST /signin/managed/start", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		r = patiently(w, r)
		err := fromConsole(r)
		if err == nil {
			err = s.signInLimit(&m.limit, w, r)
		}
		if err == nil && !available(r) {
			err = api.Errorf(api.CodeForbidden, "Provider sign-in is unavailable on this server.")
		}
		if err == nil {
			err = decode(w, r, maxSignIn, &struct{}{})
		}
		if err == nil && sessionOf(r) != "" {
			if _, e := st.SessionAccount(sessionOf(r), ""); e == nil {
				err = api.Errorf(api.CodeForbidden, "Sign out before signing in to another account.")
			} else if api.CodeOf(e) != api.CodeUnauthorized {
				err = e
			}
		}
		if err == nil {
			err = m.start(w, r, s.publicOrigin(r), s.now())
		}
		if err != nil {
			writeError(w, r, err)
		}
	})
	mux.HandleFunc("GET "+loginCallback, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		target := "/?signin_error=managed"
		if s.signInLimit(&m.limit, w, r) == nil && available(r) {
			target = m.complete(w, r, s.publicOrigin(r), s.now(), st)
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	})
}

// Discover on demand. Existing sessions and ordinary local logins continue
// to work when the identity provider cannot be reached.
func (m *managedLogin) discover(ctx context.Context, origin string, now time.Time) *loginProvider {
	m.mu.Lock()
	defer m.mu.Unlock()
	if now.Before(m.nextDiscovery) && (m.provider == nil || m.provider.oauth.RedirectURL == origin+loginCallback) {
		return m.provider
	}
	m.provider, m.nextDiscovery = nil, now.Add(15*time.Second)
	p, err := oidc.NewProvider(oidc.ClientContext(ctx, m.client), m.cfg.Issuer)
	if err != nil {
		return nil
	}
	var meta struct {
		Keys string `json:"jwks_uri"`
	}
	endpoint := p.Endpoint()
	if p.Claims(&meta) != nil || !httpsEndpoint(meta.Keys) || !httpsEndpoint(endpoint.AuthURL) || !httpsEndpoint(endpoint.TokenURL) {
		return nil
	}
	m.provider = &loginProvider{
		oauth: oauth2.Config{
			ClientID: m.cfg.ClientID, ClientSecret: m.cfg.ClientSecret,
			Endpoint: endpoint, RedirectURL: origin + loginCallback, Scopes: []string{oidc.ScopeOpenID, "profile"},
		},
		verify: p.Verifier(&oidc.Config{ClientID: m.cfg.ClientID}),
	}
	m.nextDiscovery = now.Add(time.Hour)
	return m.provider
}

func loginBinding(value string, age int) *http.Cookie {
	return &http.Cookie{Name: loginCookie, Value: value, Path: "/", MaxAge: age, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode}
}

// A cross-site provider return can carry the Lax login cookie without the
// Strict session cookie. Cancel pending returns when a different tab signs
// in or out so they cannot replace the new browser session.
func cancelLogin(w http.ResponseWriter, r *http.Request) {
	if _, err := r.Cookie(loginCookie); err == nil {
		http.SetCookie(w, loginBinding("", -1))
	}
}

func (m *managedLogin) start(w http.ResponseWriter, r *http.Request, origin string, now time.Time) error {
	p := m.discover(r.Context(), origin, now)
	if p == nil {
		return api.Errorf(api.CodeUnavailable, "The sign-in provider is unavailable. Please try again later.")
	}
	a := loginAttempt{provider: p, binding: rand.Text(), verifier: oauth2.GenerateVerifier(), nonce: rand.Text()}
	state := m.attempts.add(a, now, loginAge)
	if state == "" {
		return api.Errorf(api.CodeRateLimited, "Too many sign-ins are in progress. Try again later.")
	}
	u := p.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(a.verifier), oidc.Nonce(a.nonce))
	http.SetCookie(w, loginBinding(a.binding, int(loginAge/time.Second)))
	return reply(w, map[string]string{"url": u}, nil)
}

func (m *managedLogin) complete(w http.ResponseWriter, r *http.Request, origin string, now time.Time, st *store.Store) string {
	const failed = "/?signin_error=managed"
	q := r.URL.Query()
	binding, err := r.Cookie(loginCookie)
	if err != nil || len(q["state"]) != 1 || len(r.URL.RawQuery) > maxSignIn {
		return failed
	}
	a, ok := m.attempts.find(q.Get("state"), now, true, func(a loginAttempt) bool {
		return a.binding == binding.Value && a.provider.oauth.RedirectURL == origin+loginCallback
	})
	if !ok {
		return failed
	}
	cancelLogin(w, r)
	if value := sessionOf(r); value != "" {
		if _, err := st.SessionAccount(value, ""); err == nil || api.CodeOf(err) != api.CodeUnauthorized {
			return failed
		}
	}
	if q.Get("error") == "access_denied" {
		return "/?signin_error=cancelled"
	}
	if q.Has("error") || len(q["code"]) != 1 || q.Get("code") == "" ||
		(q.Has("iss") && (len(q["iss"]) != 1 || q.Get("iss") != m.cfg.Issuer)) {
		return failed
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(r.Context(), m.client), 15*time.Second)
	defer cancel()
	token, err := a.provider.oauth.Exchange(ctx, q.Get("code"), oauth2.VerifierOption(a.verifier))
	if err != nil {
		return failed
	}
	raw, _ := token.Extra("id_token").(string)
	id, err := a.provider.verify.Verify(ctx, raw)
	if err != nil || id.Nonce != a.nonce || id.Subject == "" || len(id.Subject) > 255 {
		return failed
	}
	var claims struct {
		Name  string `json:"name"`
		Party string `json:"azp"`
	}
	if id.Claims(&claims) != nil || (len(id.Audience) > 1 && claims.Party == "") || (claims.Party != "" && claims.Party != m.cfg.ClientID) {
		return failed
	}
	secret, err := st.SignInManaged(ctx, m.cfg.Issuer, id.Subject, claims.Name, browserLabel(r), m.cfg.MaxAccounts)
	if api.CodeOf(err) == api.CodeForbidden && m.cfg.MaxAccounts == 0 {
		return "/?signin_error=closed"
	}
	if api.CodeOf(err) == api.CodeFull {
		return "/?signin_error=capacity"
	}
	if err != nil {
		return failed
	}
	http.SetCookie(w, cookie(r, secret, sessionAge))
	return "/?signed_in=managed"
}
