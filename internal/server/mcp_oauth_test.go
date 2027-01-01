package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mcp"
	"github.com/bonito-labs/drive/internal/store"
)

const desktopCallback = "http://127.0.0.1:34567/callback"

type consentSite struct {
	t       *testing.T
	s       *Server
	web     *httptest.Server
	session *http.Cookie
	a       *store.Account
	drive   api.Drive
	id      string
	ahead   *atomic.Int64
}

func newConsentSite(t *testing.T) *consentSite {
	t.Helper()
	ctx := t.Context()
	var ahead atomic.Int64
	s, err := New(Config{Data: t.TempDir(), MCP: mcp.Handler,
		MCPRedirects: []string{"http://127.0.0.1/callback", "https://app.example.org/agent", "https://app.example.org/done/"},
		Now:          func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	web := httptest.NewTLSServer(s)
	t.Cleanup(web.Close)
	s.SetPlace(Place{URL: web.URL})
	if _, err := s.Store.Setup(ctx, "Owner", "Admin"); err != nil {
		t.Fatal(err)
	}
	value, err := s.Store.SignInManaged(ctx, "https://accounts.example", "abc", "Ada", "Browser", 1)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Store.SessionAccount(value, "")
	if err != nil {
		t.Fatal(err)
	}
	ds, err := a.Drives(ctx)
	if err != nil || len(ds) != 1 {
		t.Fatal(err, len(ds))
	}
	d, err := a.Open(ctx, ds[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpMkdir, Path: "Project/Inside"},
		{Kind: api.OpMkdir, Path: "Outside"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return &consentSite{t, s, web, &http.Cookie{Name: sessionCookie, Value: value}, a, d, ds[0].ID, &ahead}
}

func (x *consentSite) visit(method, path, body string, browser bool) *httptest.ResponseRecorder {
	if strings.HasPrefix(path, "/") {
		path = x.web.URL + path
	}
	req := httptest.NewRequestWithContext(x.t.Context(), method, path, strings.NewReader(body))
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
		if req.URL.Path == "/oauth/token" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
	}
	if browser {
		req.AddCookie(x.session)
		req.Header.Set("Origin", x.web.URL)
		req.Header.Set("Bonito-Console", "1")
	}
	w := httptest.NewRecorder()
	x.s.ServeHTTP(w, req)
	return w
}

func (x *consentSite) review(authURL string, allow, write bool, folder string) (*url.URL, error) {
	w := x.visit("GET", authURL, "", false)
	if w.Code != http.StatusSeeOther {
		return nil, fmt.Errorf("authorize: %d %s", w.Code, w.Body)
	}
	ticket, ok := strings.CutPrefix(w.Header().Get("Location"), "/agent-access#")
	if !ok || ticket == "" {
		return nil, fmt.Errorf("expected a ticket for the consent screen")
	}
	path := "/oauth/request?ticket=" + ticket
	if x.visit("GET", path, "", false).Code != http.StatusUnauthorized {
		return nil, fmt.Errorf("review without login")
	}
	w = x.visit("GET", path, "", true)
	var info struct {
		Redirect string    `json:"redirect_uri"`
		Write    bool      `json:"write"`
		Expires  time.Time `json:"expires"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &info) != nil || info.Redirect != desktopCallback ||
		(write && !info.Write) || info.Expires.IsZero() {
		return nil, fmt.Errorf("request: %d %s", w.Code, w.Body)
	}
	body, _ := json.Marshal(map[string]any{"ticket": ticket, "allow": allow, "write": write, "drive": x.id, "folder": folder})
	w = x.visit("POST", "/oauth/decision", string(body), true)
	var result struct {
		URL string `json:"url"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		return nil, fmt.Errorf("decision: %d %s", w.Code, w.Body)
	}
	if x.visit("POST", "/oauth/decision", string(body), true).Code != http.StatusNotFound {
		return nil, fmt.Errorf("decision was accepted twice")
	}
	u, err := url.Parse(result.URL)
	if err != nil || !strings.HasPrefix(result.URL, desktopCallback+"?") {
		return nil, fmt.Errorf("incorrect redirect")
	}
	return u, nil
}

// Use a real MCP SDK client for discovery, dynamic registration, PKCE, token
// exchange and tool calls. Only the two explicit browser clicks are simulated.
func TestAgentOAuthMCP(t *testing.T) {
	x := newConsentSite(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	handler, err := auth.NewAuthorizationCodeHandler(&auth.AuthorizationCodeHandlerConfig{
		Client: x.web.Client(),
		DynamicClientRegistrationConfig: &auth.DynamicClientRegistrationConfig{
			Metadata: &oauthex.ClientRegistrationMetadata{RedirectURIs: []string{desktopCallback}, TokenEndpointAuthMethod: "none"},
		},
		AuthorizationCodeFetcher: func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
			u, err := x.review(args.URL, true, false, "Project")
			if err != nil {
				return nil, err
			}
			return &auth.AuthorizationResult{Code: u.Query().Get("code"), State: u.Query().Get("state"), Iss: u.Query().Get("iss")}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "reviewer", Version: "1"}, nil)
	conn, err := client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint: x.web.URL + "/mcp", HTTPClient: x.web.Client(), OAuthHandler: handler, DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	items, err := conn.CallTool(ctx, &sdk.CallToolParams{Name: "list", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	result, _ := json.Marshal(items.Content)
	if items.IsError || !strings.Contains(string(result), "Project") || strings.Contains(string(result), "Outside") {
		t.Errorf("unexpected folder contents: %s", result)
	}
	items, err = conn.CallTool(ctx, &sdk.CallToolParams{Name: "list", Arguments: map[string]any{"path": "Project"}})
	if err != nil {
		t.Fatal(err)
	}
	result, _ = json.Marshal(items.Content)
	if items.IsError || !strings.Contains(string(result), "Inside") {
		t.Errorf("approved folder not readable: %s", result)
	}
	tools, err := conn.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "write" || tool.Name == "delete" {
			t.Errorf("read-only client can %s", tool.Name)
		}
	}
}

// The reusable request values below let tests vary a single consent or
// redemption constraint while keeping every other field the same.
func (x *consentSite) start() (string, url.Values) {
	x.t.Helper()
	w := x.visit("POST", "/oauth/register", `{"redirect_uris":["`+desktopCallback+`"],"token_endpoint_auth_method":"none"}`, false)
	var app struct {
		ID string `json:"client_id"`
	}
	if w.Code != http.StatusCreated || json.Unmarshal(w.Body.Bytes(), &app) != nil || app.ID == "" {
		x.t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	v := oauth2.GenerateVerifier()
	q := url.Values{"response_type": {"code"}, "client_id": {app.ID}, "redirect_uri": {desktopCallback}, "state": {"opaque state + &"},
		"code_challenge": {oauth2.S256ChallengeFromVerifier(v)}, "code_challenge_method": {"S256"}, "resource": {x.web.URL + "/mcp"}, "scope": {"drive:read drive:write"}}
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {app.ID}, "resource": q["resource"], "redirect_uri": {desktopCallback}, "code_verifier": {v}}
	return "/oauth/authorize?" + q.Encode(), form
}

func (x *consentSite) approved() url.Values {
	authURL, form := x.start()
	callback, err := x.review(authURL, true, true, "Project")
	if err != nil {
		x.t.Fatal(err)
	}
	q := callback.Query()
	if q.Get("code") == "" || q.Get("state") != "opaque state + &" {
		x.t.Fatal("lost code or state")
	}
	form.Set("code", q.Get("code"))
	return form
}

func TestAgentOAuthGrant(t *testing.T) {
	x := newConsentSite(t)
	ctx := t.Context()
	form := x.approved()
	apply := func(values url.Values) *httptest.ResponseRecorder {
		return x.visit("POST", "/oauth/token", values.Encode(), false)
	}
	for k, v := range map[string]string{"resource": "https://elsewhere.example/mcp", "client_id": "other", "redirect_uri": "http://127.0.0.1:5000/callback", "code_verifier": oauth2.GenerateVerifier()} {
		old := form.Get(k)
		form.Set(k, v)
		if apply(form).Code != http.StatusBadRequest {
			t.Fatalf("accepted mismatched %s", k)
		}
		form.Set(k, old)
	}
	w := apply(form)
	var token struct {
		Access string `json:"access_token"`
		Scope  string `json:"scope"`
		TTL    int    `json:"expires_in"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &token) != nil || token.Access == "" || token.Scope != "drive:read drive:write" ||
		token.TTL != 86400 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("token response: %d, %q, %d", w.Code, token.Scope, token.TTL)
	}
	if apply(form).Code != http.StatusBadRequest {
		t.Fatal("reused authorization code")
	}
	if _, err := x.s.Account(token.Access); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatal("MCP grant reached another API", err)
	}
	if _, err := x.s.Store.MCPAccount(token.Access, "", "https://other.example/mcp"); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatal("wrong audience", err)
	}
	a, err := x.s.Store.MCPAccount(token.Access, "", x.web.URL+"/mcp")
	if err != nil {
		t.Fatal(err)
	}
	ds, err := a.Drives(ctx)
	if err != nil || len(ds) != 1 || ds[0].ID != x.id || !ds[0].Write || ds[0].Prefix != "Project" {
		t.Fatal(ds, err)
	}
	d, err := a.Open(ctx, x.id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: "Outside/Published"}}}); api.CodeOf(err) != api.CodeForbidden {
		t.Fatal("edit beyond approved folder", err)
	}
	if _, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: "Project/Published"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := x.drive.Stat(ctx, "Project/Published"); err != nil {
		t.Fatal(err)
	}
	me, err := a.Me(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = x.a.RevokeToken(ctx, me.Token.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = d.Info(ctx); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatal("revoked connection remained active", err)
	}
}

func TestAgentOAuthDeclineAndLogout(t *testing.T) {
	x := newConsentSite(t)
	ctx := t.Context()
	authURL, _ := x.start()
	u, err := x.review(authURL, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Get("error") != "access_denied" || u.Query().Has("code") {
		t.Fatal("decline should return access_denied")
	}
	form := x.approved()
	tokens, err := x.a.Tokens(ctx)
	if err != nil || len(tokens) != 1 {
		t.Fatal("an unredeemed code created a token", len(tokens), err)
	}
	if err := x.s.Store.EndSession(ctx, x.session.Value); err != nil {
		t.Fatal(err)
	}
	if w := x.visit("POST", "/oauth/token", form.Encode(), false); w.Code != http.StatusBadRequest {
		t.Fatal("signed-out session issued access")
	}
}

func TestAgentOAuthConcurrentRedemption(t *testing.T) {
	x := newConsentSite(t)
	form := x.approved().Encode()
	const clients = 8
	start := make(chan struct{})
	results := make(chan int, clients)
	for range clients {
		go func() {
			<-start
			results <- x.visit("POST", "/oauth/token", form, false).Code
		}()
	}
	close(start)
	accepted := 0
	for range clients {
		switch status := <-results; status {
		case http.StatusOK:
			accepted++
		case http.StatusBadRequest:
		default:
			t.Errorf("unexpected response %d", status)
		}
	}
	if accepted != 1 {
		t.Fatalf("one code issued %d connections", accepted)
	}
}

func TestAgentOAuthExpiry(t *testing.T) {
	x := newConsentSite(t)
	authURL, _ := x.start()
	w := x.visit("GET", authURL, "", false)
	key := strings.TrimPrefix(w.Header().Get("Location"), "/agent-access#")
	if key == "" {
		t.Fatal("missing consent screen")
	}
	x.ahead.Add(int64(loginAge))
	if x.visit("GET", "/oauth/request?ticket="+key, "", true).Code != http.StatusNotFound {
		t.Fatal("old request still active")
	}
	form := x.approved()
	x.ahead.Add(int64(time.Minute))
	if x.visit("POST", "/oauth/token", form.Encode(), false).Code != http.StatusBadRequest {
		t.Fatal("old code still active")
	}
	form = x.approved()
	w = x.visit("POST", "/oauth/token", form.Encode(), false)
	var token struct {
		Access string `json:"access_token"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &token) != nil || token.Access == "" {
		t.Fatalf("fresh code exchange: %d", w.Code)
	}
	x.ahead.Add(int64(24 * time.Hour))
	if _, err := x.s.Store.MCPAccount(token.Access, "", x.web.URL+"/mcp"); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatal("expired connection remained active", err)
	}
}

func TestAgentOAuthApprovalFollowsFolderIdentity(t *testing.T) {
	x := newConsentSite(t)
	form := x.approved()
	ctx := t.Context()
	project, err := x.drive.Stat(ctx, "Project")
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []api.Op{{Kind: api.OpMove, Path: "Project", To: "Renamed", Base: project.Rev}, {Kind: api.OpMkdir, Path: "Project"}} {
		if _, err = x.drive.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}}); err != nil {
			t.Fatal(err)
		}
	}
	if w := x.visit("POST", "/oauth/token", form.Encode(), false); w.Code != http.StatusBadRequest {
		t.Fatal("approved a replacement folder")
	}
}

func TestAgentOAuthChoices(t *testing.T) {
	x := newConsentSite(t)
	authURL, _ := x.start()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	for field, value := range map[string]string{
		"resource": x.web.URL + "/v1", "redirect_uri": "https://other.example/agent",
		"code_challenge_method": "plain", "code_challenge": "", "scope": "administrator",
	} {
		q := u.Query()
		q.Set(field, value)
		w := x.visit("GET", "/oauth/authorize?"+q.Encode(), "", false)
		if w.Code != http.StatusBadRequest || w.Header().Get("Location") != "" {
			t.Errorf("invalid %s reached a redirect", field)
		}
	}
	q := u.Query()
	q.Set("scope", "drive:read")
	key := strings.TrimPrefix(x.visit("GET", "/oauth/authorize?"+q.Encode(), "", false).Header().Get("Location"), "/agent-access#")
	if key == "" {
		t.Fatal("missing ticket")
	}
	for _, tc := range []struct {
		write  bool
		folder string
	}{{true, "Project"}, {false, "missing"}, {false, "../Outside"}} {
		body, _ := json.Marshal(map[string]any{"ticket": key, "allow": true, "drive": x.id, "write": tc.write, "folder": tc.folder})
		if w := x.visit("POST", "/oauth/decision", string(body), true); w.Code != http.StatusBadRequest {
			t.Errorf("%+v accepted: %d", tc, w.Code)
		}
	}
	if w := x.visit("GET", "/oauth/request?ticket="+key, "", true); w.Code != http.StatusOK {
		t.Fatal("user cannot correct an invalid folder")
	}
}

func TestAgentOAuthCallbacks(t *testing.T) {
	x := newConsentSite(t)
	for _, tc := range []struct {
		callback string
		ok       bool
	}{
		{desktopCallback, true}, {"http://127.0.0.1:49152/callback", true}, {"https://app.example.org/agent", true},
		{"https://app.example.org/done/", true}, {"https://app.example.org/done", false},
		{"https://app.example.org/agent/", false}, {"https://app.example.org/./done/", false},
		{"http://127.0.0.1/callback", false}, {"http://127.0.0.1:55555/other", false},
		{"https://app.example.org/agent?next=elsewhere", false}, {"https://elsewhere.example.org/agent", false},
	} {
		body, _ := json.Marshal(map[string]any{"redirect_uris": []string{tc.callback}})
		got := x.visit("POST", "/oauth/register", string(body), false)
		if (got.Code == http.StatusCreated) != tc.ok {
			t.Errorf("%q: %d", tc.callback, got.Code)
		}
	}
	for _, invalid := range []string{"http://drive.example.org/callback", "https://someone@app.example.org/cb", "http://localhost:4000/cb", "http://127.0.0.1:0/cb", "https://app.example.org/cb#test"} {
		if _, err := parseMCPRedirect(invalid, true); err == nil {
			t.Errorf("accepted callback %q", invalid)
		}
	}
	if w := x.visit("GET", "https://elsewhere.example.org/.well-known/oauth-authorization-server", "", false); w.Code != http.StatusNotFound {
		t.Fatal("advertised metadata for a different origin")
	}
	x.s.SetPlace(Place{URL: "https://Drive.Example.org:443"})
	w := x.visit("GET", "https://drive.example.org/.well-known/oauth-protected-resource/mcp", "", false)
	var metadata struct{ Resource string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &metadata) != nil || metadata.Resource != "https://drive.example.org/mcp" {
		t.Fatal("resource did not match browser origin", w.Code, w.Body)
	}
}
