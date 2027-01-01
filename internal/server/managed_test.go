package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"

	"github.com/bonito-labs/drive/internal/api"
)

const (
	testClientID     = "bonito-test-client"
	testClientSecret = "local-test-value"
	managedStart     = setupURL + "/signin/managed/start"
)

// testProvider serves discovery and signed ID tokens over a private TLS
// connection. The test browser follows the authorization URL, while Bonito
// alone has the verifier needed to exchange the resulting one-use code.
type testProvider struct {
	*httptest.Server
	discoveries, exchanges atomic.Int32
	offline                atomic.Bool
}

func newTestProvider(t *testing.T) *testProvider {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, new(jose.SignerOptions).WithHeader("kid", "test"))
	if err != nil {
		t.Fatal(err)
	}
	p := &testProvider{}
	type grant struct{ challenge, token string }
	var codes sync.Map
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		p.discoveries.Add(1)
		if p.offline.Load() {
			http.Error(w, "test provider offline", http.StatusServiceUnavailable)
			return
		}
		base := "https://" + r.Host
		writeJSON(w, 200, map[string]any{
			"issuer": base, "authorization_endpoint": base + "/authorize", "token_endpoint": base + "/token",
			"jwks_uri": base + "/keys", "id_token_signing_alg_values_supported": []string{"ES256"},
		})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, 200, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{
			{Key: &key.PublicKey, KeyID: "test", Algorithm: "ES256", Use: "sig"},
		}})
	})
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("client_id") != testClientID || q.Get("redirect_uri") != setupURL+loginCallback ||
			q.Get("response_type") != "code" || q.Get("scope") != "openid profile" ||
			q.Get("state") == "" || q.Get("nonce") == "" || q.Get("state") == q.Get("nonce") ||
			q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" ||
			q.Has("code_verifier") || q.Has("client_secret") {
			http.Error(w, "incorrect authorization request", 400)
			return
		}
		issuer := "https://" + r.Host
		reply := url.Values{"state": {q.Get("state")}, "iss": {issuer}}
		claims := map[string]any{
			"iss": issuer, "sub": r.Header.Get("Test-Subject"), "aud": testClientID,
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(), "nonce": q.Get("nonce"), "name": "Ada",
		}
		switch r.Header.Get("Test-Response") {
		case "denied":
			reply.Set("error", "access_denied")
			http.Redirect(w, r, setupURL+loginCallback+"?"+reply.Encode(), http.StatusFound)
			return
		case "expired":
			claims["exp"] = time.Now().Add(-time.Hour).Unix()
		case "nonce":
			claims["nonce"] = "different"
		case "issuer":
			claims["iss"] = issuer + "/other"
		case "audience":
			claims["aud"] = "other-client"
		case "multiple audiences":
			claims["aud"] = []string{testClientID, "other-client"}
		case "party":
			claims["azp"] = "other-client"
		case "subject":
			delete(claims, "sub")
		}
		token, err := jwt.Signed(signer).Claims(claims).Serialize()
		if err != nil {
			t.Error(err)
			http.Error(w, "could not issue test token", 500)
			return
		}
		code := rand.Text()
		codes.Store(code, grant{q.Get("code_challenge"), token})
		reply.Set("code", code)
		http.Redirect(w, r, setupURL+loginCallback+"?"+reply.Encode(), http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		p.exchanges.Add(1)
		user, password, ok := r.BasicAuth()
		if !ok || user != testClientID || password != testClientSecret ||
			r.PostFormValue("grant_type") != "authorization_code" || r.PostFormValue("redirect_uri") != setupURL+loginCallback {
			http.Error(w, "incorrect client or callback", 400)
			return
		}
		value, ok := codes.LoadAndDelete(r.PostFormValue("code"))
		verifier := r.PostFormValue("code_verifier")
		if !ok || verifier == "" || oauth2.S256ChallengeFromVerifier(verifier) != value.(grant).challenge {
			http.Error(w, "incorrect code or verifier", 400)
			return
		}
		writeJSON(w, 200, map[string]string{"access_token": "local-provider-token", "token_type": "Bearer", "id_token": value.(grant).token})
	})
	p.Server = httptest.NewTLSServer(mux)
	t.Cleanup(p.Close)
	return p
}

func (p *testProvider) config(limit int) *ManagedConfig {
	return &ManagedConfig{
		Issuer: p.URL, ClientID: testClientID, ClientSecret: testClientSecret,
		Provider: " Example ", MaxAccounts: limit, transport: p.Client().Transport,
	}
}

func managedSite(t *testing.T, cfg Config) *Server {
	t.Helper()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.SetPlace(Place{URL: setupURL})
	return s
}

func managedPage(s *Server, method, target, origin string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader("{}"))
	if origin != "" {
		r.Header.Set("Origin", origin)
		r.Header.Set("Bonito-Console", "1")
		r.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func managedStatus(t *testing.T, s *Server, available, signup bool) {
	t.Helper()
	w := managedPage(s, "GET", setupURL+"/signin/managed", "")
	var status struct {
		Available, Signup bool
		Provider          string
	}
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &status) != nil ||
		status.Available != available || status.Signup != signup || (available && status.Provider != "Example") ||
		(!available && status.Provider != "") || strings.Contains(w.Body.String(), testClientSecret) {
		t.Fatalf("managed availability: %d %s", w.Code, w.Body)
	}
}

func (p *testProvider) authorize(t *testing.T, s *Server, subject, response string) (string, *http.Cookie) {
	t.Helper()
	w := managedPage(s, "POST", managedStart, setupURL)
	var start struct{ URL string }
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &start) != nil ||
		!strings.HasPrefix(start.URL, p.URL+"/authorize?") || strings.Contains(start.URL, testClientSecret) {
		t.Fatalf("start managed sign-in: %d %s", w.Code, w.Body)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("got %d cookies at start", len(cookies))
	}
	c := cookies[0]
	if c.Name != loginCookie || c.Value == "" || c.Path != "/" || c.Domain != "" || !c.HttpOnly || !c.Secure ||
		c.SameSite != http.SameSiteLaxMode || c.MaxAge != int(loginAge/time.Second) || strings.Contains(start.URL, c.Value) {
		t.Fatal("missing or exposed browser binding")
	}
	req, err := http.NewRequestWithContext(t.Context(), "GET", start.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Test-Subject", subject)
	req.Header.Set("Test-Response", response)
	// Only contact the local provider. Serve the redirect in-process below.
	res, err := p.Client().Transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	target := res.Header.Get("Location")
	if res.StatusCode != http.StatusFound || !strings.HasPrefix(target, setupURL+loginCallback+"?") {
		t.Fatalf("authorization request failed: %d", res.StatusCode)
	}
	return target, c
}

func managedFinish(t *testing.T, s *Server, target, want string, cookies ...*http.Cookie) *http.Cookie {
	t.Helper()
	w := managedPage(s, "GET", target, "", cookies...)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != want ||
		w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("callback: %d, redirect %q, want %q", w.Code, w.Header().Get("Location"), want)
	}
	var session *http.Cookie
	var cleared bool
	for _, c := range w.Result().Cookies() {
		switch c.Name {
		case sessionCookie:
			session = c
		case loginCookie:
			cleared = c.MaxAge < 0 && c.Value == ""
		}
	}
	if want != "/?signed_in=managed" {
		if session != nil {
			t.Fatal("failed callback issued a session")
		}
		return nil
	}
	if !cleared || session == nil || session.Value == "" || !session.HttpOnly || !session.Secure ||
		session.SameSite != http.SameSiteStrictMode || session.MaxAge != int(sessionAge/time.Second) {
		t.Fatal("callback did not replace the temporary binding with a normal secure session")
	}
	return session
}

func TestManagedLogin(t *testing.T) {
	p := newTestProvider(t)
	dir := t.TempDir()
	s := managedSite(t, Config{Data: dir, Managed: p.config(1)})
	if _, err := s.SetupOwner(t.Context(), "Operator", "Server"); err != nil {
		t.Fatal(err)
	}
	managedStatus(t, s, true, true)
	if p.discoveries.Load() != 0 {
		t.Fatal("reading the sign-in screen contacted the provider")
	}
	login := func() (*http.Cookie, api.Me, api.DriveInfo) {
		t.Helper()
		target, binding := p.authorize(t, s, "123", "")
		session := managedFinish(t, s, target, "/?signed_in=managed", binding)
		var me api.Me
		w := managedPage(s, "GET", setupURL+"/v1/me", setupURL, session)
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &me) != nil || me.User.Name != "Ada" || me.User.Admin || me.Token.Kind != api.DeviceToken {
			t.Fatalf("managed browser: %d %s", w.Code, w.Body)
		}
		var all struct{ Drives []api.DriveInfo }
		w = managedPage(s, "GET", setupURL+"/v1/drives", setupURL, session)
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &all) != nil || len(all.Drives) != 1 ||
			all.Drives[0].Name != "Drive" || all.Drives[0].Role != api.Owner {
			t.Fatalf("first drive: %d %s", w.Code, w.Body)
		}
		return session, me, all.Drives[0]
	}
	session, first, before := login()
	if w := managedPage(s, "POST", managedStart, setupURL, session); w.Code != 403 || w.Header().Get("Set-Cookie") != "" {
		t.Fatalf("started another sign-in with an active session: %d", w.Code)
	}
	target, binding := p.authorize(t, s, "456", "")
	managedFinish(t, s, target, "/?signin_error=capacity", binding)
	if w := managedPage(s, "DELETE", setupURL+"/v1/session", setupURL, session); w.Code != 204 {
		t.Fatalf("sign out: %d", w.Code)
	}
	if w := managedPage(s, "GET", setupURL+"/v1/me", setupURL, session); w.Code != 401 {
		t.Fatalf("old session still works: %d", w.Code)
	}
	pending, oldBinding := p.authorize(t, s, "123", "")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = managedSite(t, Config{Data: dir, Managed: p.config(0)})
	managedStatus(t, s, true, false)
	managedFinish(t, s, pending, "/?signin_error=managed", oldBinding)
	target, binding = p.authorize(t, s, "456", "")
	managedFinish(t, s, target, "/?signin_error=closed", binding)
	again, second, after := login()
	if session.Value == again.Value || first.User.ID != second.User.ID || first.Token.ID == second.Token.ID || before.ID != after.ID {
		t.Fatal("returning user did not get a fresh session on the original drive")
	}
}

func TestManagedLoginAvailability(t *testing.T) {
	managedStatus(t, setupSite(t, t.TempDir(), ""), false, false)
	p := newTestProvider(t)
	s := managedSite(t, Config{Data: t.TempDir(), Managed: p.config(1), SetupCode: setupCode})
	managedStatus(t, s, false, false)
	if _, err := s.SetupOwner(t.Context(), "Owner", "Server"); err != nil {
		t.Fatal(err)
	}
	managedStatus(t, s, false, false)
	if w := managedPage(s, "POST", managedStart, setupURL); w.Code != 403 {
		t.Fatalf("sign-in before owner setup: %d", w.Code)
	}
	claim := setupRequest(s, setupURL, setupURL, setupCode)
	if claim.Code != 200 || len(claim.Result().Cookies()) != 1 {
		t.Fatal("could not claim owner")
	}
	managedStatus(t, s, false, false)
	if w := managedPage(s, "GET", setupURL+"/v1/me", setupURL, claim.Result().Cookies()[0]); w.Code != 200 {
		t.Fatalf("could not confirm setup: %d", w.Code)
	}
	managedStatus(t, s, true, true)
	for _, pair := range [][2]string{
		{setupURL, ""}, {setupURL, "https://elsewhere.example"}, {"https://elsewhere.example", "https://elsewhere.example"},
		{"http://drive.example.com", "http://drive.example.com"},
	} {
		w := managedPage(s, "POST", pair[0]+"/signin/managed/start", pair[1])
		if w.Code != 403 || w.Header().Get("Set-Cookie") != "" {
			t.Errorf("accepted %v: %d", pair, w.Code)
		}
	}
	if p.discoveries.Load() != 0 {
		t.Fatal("unavailable or foreign requests reached the provider")
	}
}

func TestManagedLoginConfiguration(t *testing.T) {
	p := newTestProvider(t)
	for name, change := range map[string]func(*ManagedConfig){
		"plain HTTP":      func(c *ManagedConfig) { c.Issuer = strings.Replace(c.Issuer, "https:", "http:", 1) },
		"issuer query":    func(c *ManagedConfig) { c.Issuer += "?client=other" },
		"missing ID":      func(c *ManagedConfig) { c.ClientID = "" },
		"missing secret":  func(c *ManagedConfig) { c.ClientSecret = "  " },
		"negative limit":  func(c *ManagedConfig) { c.MaxAccounts = -1 },
		"multiline label": func(c *ManagedConfig) { c.Provider = "first\nsecond" },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := p.config(1)
			change(cfg)
			if s, err := New(Config{Data: t.TempDir(), Managed: cfg}); err == nil {
				s.Close()
				t.Fatal("accepted invalid managed configuration")
			} else if strings.Contains(err.Error(), testClientSecret) {
				t.Fatal("configuration error included the client secret")
			}
		})
	}
}

func TestManagedLoginDiscoveryRecovers(t *testing.T) {
	p := newTestProvider(t)
	p.offline.Store(true)
	var ahead atomic.Int64
	s := managedSite(t, Config{Data: t.TempDir(), Managed: p.config(1), Now: func() time.Time {
		return time.Now().Add(time.Duration(ahead.Load()))
	}})
	owner, err := s.SetupOwner(t.Context(), "Operator", "Server")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		w := managedPage(s, "POST", managedStart, setupURL)
		if w.Code != 503 || w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), "test provider offline") {
			t.Fatalf("provider unavailable: %d %s", w.Code, w.Body)
		}
	}
	if p.discoveries.Load() != 1 {
		t.Fatal("failed discovery was retried immediately")
	}
	if _, err := s.Account(owner.Secret); err != nil {
		t.Fatalf("provider outage blocked ordinary sign-in: %v", err)
	}
	p.offline.Store(false)
	ahead.Store(int64(time.Minute))
	target, binding := p.authorize(t, s, "123", "")
	managedFinish(t, s, target, "/?signed_in=managed", binding)
}

func TestManagedLoginBinding(t *testing.T) {
	p := newTestProvider(t)
	var ahead atomic.Int64
	s := managedSite(t, Config{Data: t.TempDir(), Managed: p.config(1), Now: func() time.Time {
		return time.Now().Add(time.Duration(ahead.Load()))
	}})
	if _, err := s.SetupOwner(t.Context(), "Operator", "Server"); err != nil {
		t.Fatal(err)
	}
	const failed = "/?signin_error=managed"
	target, binding := p.authorize(t, s, "123", "")
	cancelled, other := p.authorize(t, s, "456", "denied")
	managedFinish(t, s, target, failed)
	managedFinish(t, s, target, failed, other)
	managedFinish(t, s, target+"&state=duplicate", failed, binding)
	managedFinish(t, s, strings.Replace(target, setupURL, "https://elsewhere.example", 1), failed, binding)
	managedFinish(t, s, cancelled, "/?signin_error=cancelled", other)
	managedFinish(t, s, cancelled, failed, other)
	duplicate, firstCookie := p.authorize(t, s, "456", "")
	managedFinish(t, s, duplicate+"&code=duplicate", failed, firstCookie)
	wrongIssuer, nextCookie := p.authorize(t, s, "456", "")
	managedFinish(t, s, strings.Replace(wrongIssuer, "iss=", "iss=other", 1), failed, nextCookie)
	if p.exchanges.Load() != 0 {
		t.Fatal("an unbound or cancelled request reached the token endpoint")
	}
	managedFinish(t, s, target, "/?signed_in=managed", binding)
	managedFinish(t, s, target, failed, binding)
	expired, old := p.authorize(t, s, "123", "")
	ahead.Store(int64(loginAge + time.Second))
	managedFinish(t, s, expired, failed, old)
	if p.exchanges.Load() != 1 {
		t.Fatal("a completed or expired attempt reached the token endpoint")
	}
}

func TestManagedLoginKeepsNewerSession(t *testing.T) {
	p := newTestProvider(t)
	s := managedSite(t, Config{Data: t.TempDir(), Managed: p.config(1)})
	owner, err := s.SetupOwner(t.Context(), "Operator", "Server")
	if err != nil {
		t.Fatal(err)
	}
	target, binding := p.authorize(t, s, "123", "")

	// Another tab signs in locally while the first waits on the provider.
	req := httptest.NewRequest("POST", setupURL+"/v1/session", strings.NewReader(`{"token":"`+owner.Secret+`"}`))
	req.Header.Set("Origin", setupURL)
	req.Header.Set("Bonito-Console", "1")
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(binding)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	var session *http.Cookie
	var cleared bool
	for _, c := range w.Result().Cookies() {
		switch c.Name {
		case sessionCookie:
			session = c
		case loginCookie:
			cleared = c.MaxAge < 0 && c.Value == ""
		}
	}
	if w.Code != 204 || session == nil {
		t.Fatalf("ordinary sign-in failed: %d", w.Code)
	}
	// A cross-site redirect will omit the Strict session cookie. The Lax
	// binding for the older attempt must have been cleared in the other tab.
	if !cleared {
		t.Error("ordinary sign-in kept the pending managed login cookie")
	}
	// If both cookies arrive together, keep the active session as well.
	w = managedPage(s, "GET", target, "", binding, session)
	if w.Code != http.StatusSeeOther || p.exchanges.Load() != 0 {
		t.Fatalf("processed an older login after another sign-in: status %d, exchanges %d", w.Code, p.exchanges.Load())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie {
			t.Error("delayed callback replaced the newer browser session")
		}
	}
	w = managedPage(s, "GET", setupURL+"/v1/me", setupURL, session)
	var me api.Me
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &me) != nil || !me.User.Admin || me.User.Name != "Operator" {
		t.Fatal("delayed callback ended the newer sign-in")
	}
}

func TestManagedLoginClaims(t *testing.T) {
	p := newTestProvider(t)
	s := managedSite(t, Config{Data: t.TempDir(), Managed: p.config(1)})
	if _, err := s.SetupOwner(t.Context(), "Operator", "Server"); err != nil {
		t.Fatal(err)
	}
	for _, response := range []string{"expired", "nonce", "issuer", "audience", "multiple audiences", "party", "subject"} {
		t.Run(response, func(t *testing.T) {
			target, binding := p.authorize(t, s, "123", response)
			managedFinish(t, s, target, "/?signin_error=managed", binding)
		})
	}
	// Rejected tokens must not take the last enrollment slot.
	target, binding := p.authorize(t, s, "456", "")
	managedFinish(t, s, target, "/?signed_in=managed", binding)
}
