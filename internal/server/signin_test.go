package server

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

type site struct {
	t     *testing.T
	s     *Server
	url   string
	token string // the owner's, on their laptop
	boss  api.Account
	drive api.DriveInfo
	logs  *safeBuffer
	ahead atomic.Int64
	still atomic.Pointer[time.Time] // where the clock stands, unless it runs
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func open(t *testing.T) *site {
	t.Helper()
	x := &site{t: t, logs: &safeBuffer{}}
	logger := slog.New(slog.NewTextHandler(x.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	before := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(before) })
	s, err := New(Config{
		Data: t.TempDir(), Name: "home", Log: logger,
		Now: func() time.Time {
			now := time.Now()
			if at := x.still.Load(); at != nil {
				now = *at
			}
			return now.Add(time.Duration(x.ahead.Load()))
		},
		MCP: func(open func(*http.Request) (api.Drive, error)) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := open(r); err != nil {
					writeError(w, r, err)
				}
			})
		},
	})
	x.must(err)
	web := httptest.NewServer(s)
	t.Cleanup(func() {
		s.Close()
		web.Close()
	})
	x.s, x.url = s, web.URL
	s.SetPlace(Place{URL: web.URL})
	owner, err := s.Store.Setup(t.Context(), "Boss", "laptop")
	x.must(err)
	x.token = owner.Secret
	x.boss = client.New(x.as(x.token))
	x.drive, err = x.boss.CreateDrive(t.Context(), "photos")
	x.must(err)
	return x
}

func (x *site) pass(d time.Duration) { x.ahead.Add(int64(d)) }

func (x *site) must(err error) {
	x.t.Helper()
	if err != nil {
		x.t.Fatal(err)
	}
}

func (x *site) as(token string) client.Config {
	return client.Config{URL: x.url, Token: token, Patience: -1}
}

// ask sends a request and returns the status, the reply and the session cookie it set.
func (x *site) ask(method, path, body string, header ...string) (int, string, *http.Cookie) {
	x.t.Helper()
	r, err := http.NewRequest(method, x.url+path, strings.NewReader(body))
	x.must(err)
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(header); i += 2 {
		if header[i] == "Host" {
			r.Host = header[i+1]
		} else {
			r.Header.Set(header[i], header[i+1])
		}
	}
	resp, err := http.DefaultClient.Do(r)
	x.must(err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	x.must(err)
	var set *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == sessionCookie {
			set = c
		}
	}
	return resp.StatusCode, string(data), set
}

// page sends a request as the console does.
func (x *site) page(method, path, body, cookie string, header ...string) (int, string, *http.Cookie) {
	x.t.Helper()
	all := []string{"Bonito-Console", "1", "Origin", x.url, "User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)"}
	if cookie != "" {
		all = append(all, "Cookie", sessionCookie+"="+cookie)
	}
	return x.ask(method, path, body, append(all, header...)...)
}

func (x *site) code(link string) string {
	x.t.Helper()
	l, err := client.ParseLink(link)
	x.must(err)
	return l.Code
}

func (x *site) signInCode() string {
	x.t.Helper()
	link, err := client.SignInLink(x.t.Context(), x.as(x.token), 0)
	x.must(err)
	return x.code(link.URL)
}

func (x *site) browser() string {
	x.t.Helper()
	status, body, c := x.page("POST", "/v1/session", `{"code":"`+x.signInCode()+`"}`, "")
	if status != 204 || c == nil {
		x.t.Fatal(status, body)
	}
	return c.Value
}

func (x *site) invite(role api.Role) string {
	x.t.Helper()
	i, err := x.boss.CreateInvite(x.t.Context(), "photos", role, 0)
	x.must(err)
	if !strings.HasPrefix(i.URL, x.url+"/join#") {
		x.t.Fatal("invite link:", i.URL)
	}
	return x.code(i.URL)
}

func TestSignInLinks(t *testing.T) {
	x := open(t)
	ctx := t.Context()
	link, err := client.SignInLink(ctx, x.as(x.token), 0)
	x.must(err)
	parsed, err := client.ParseLink(link.URL)
	if err != nil || parsed.Kind != "signin" || parsed.URL != x.url {
		t.Fatal(parsed, err)
	}
	made, err := client.Redeem(ctx, x.as(""), parsed.Code, "desktop")
	x.must(err)
	me, err := client.New(x.as(made.Secret)).Me(ctx)
	if err != nil || me.User.Name != "Boss" || me.Token.Label != "desktop" || me.Token.Kind != api.DeviceToken {
		t.Fatal(me, err)
	}
	if _, err := client.Redeem(ctx, x.as(""), parsed.Code, "desktop"); api.CodeOf(err) != api.CodeNotFound {
		t.Error("used twice:", err)
	}
	code := x.signInCode()
	x.pass(5 * time.Minute)
	if _, err := client.Redeem(ctx, x.as(""), code, "desktop"); api.CodeOf(err) != api.CodeNotFound {
		t.Error("expired:", err)
	}

	// Without the console's header there is no cookie, and a token cannot be traded.
	status, body, c := x.ask("POST", "/v1/session", `{"token":"`+x.token+`","label":"x"}`)
	if status != 400 || c != nil {
		t.Error(status, body)
	}
	status, body, c = x.ask("POST", "/v1/session", `{"code":"`+x.signInCode()+`","label":"x"}`)
	if status != 200 || c != nil || !strings.Contains(body, `"token"`) {
		t.Error(status, body)
	}
	// A form on another site can set neither the header nor this server's origin.
	for _, origin := range []string{"", "http://evil.example"} {
		status, _, c := x.ask("POST", "/v1/session", `{"code":"`+x.signInCode()+`"}`, "Bonito-Console", "1", "Origin", origin)
		if status != 403 || c != nil {
			t.Error("signing a browser in from", origin, status)
		}
	}
}

func TestBrowserLabel(t *testing.T) {
	const safari = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko)"
	for agent, want := range map[string]string{safari + " Version/26.0 Safari/605.1.15": "Browser on Mac", safari + " BonitoDrive/1": "Bonito Drive on Mac", "": "Browser"} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("User-Agent", agent)
		if got := browserLabel(r); got != want {
			t.Errorf("%q is called %q, want %q", agent, got, want)
		}
	}
}

func TestBrowser(t *testing.T) {
	x := open(t)
	status, body, c := x.page("POST", "/v1/session", `{"code":"`+x.signInCode()+`"}`, "")
	if status != 204 || c == nil || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Secure || c.MaxAge != 30*86400 {
		t.Fatal(status, body, c)
	}
	cookie := c.Value
	status, body, c = x.ask("GET", "/v1/me", "", "Cookie", sessionCookie+"="+cookie)
	if status != 200 || !strings.Contains(body, `"Browser on Mac"`) || c == nil || c.Value != cookie {
		t.Fatal("me:", status, body, c)
	}

	post := func(header ...string) int {
		header = append(header, "Cookie", sessionCookie+"="+cookie)
		status, _, _ := x.ask("POST", "/v1/drives", `{"name":"`+api.NewKey()+`"}`, header...)
		return status
	}
	for name, header := range map[string][]string{
		"no header":            {"Origin", x.url},
		"no origin":            {"Bonito-Console", "1"},
		"another origin":       {"Bonito-Console", "1", "Origin", "http://evil.example"},
		"another port":         {"Bonito-Console", "1", "Origin", "http://127.0.0.1:1"},
		"https on plain":       {"Bonito-Console", "1", "Origin", strings.Replace(x.url, "http:", "https:", 1)},
		"null origin":          {"Bonito-Console", "1", "Origin", "null"},
		"a form from anywhere": {},
	} {
		if status := post(header...); status != 403 {
			t.Error(name, status)
		}
	}
	if status := post("Bonito-Console", "1", "Origin", x.url); status != 200 {
		t.Error("the console:", status)
	}
	// This peer is loopback, so it may be a proxy that ends TLS.
	secure := strings.Replace(x.url, "http:", "https:", 1)
	if status := post("Bonito-Console", "1", "Origin", secure, "X-Forwarded-Proto", "https"); status != 200 {
		t.Error("behind a proxy:", status)
	}
	// The token wins over the cookie, and needs neither header nor origin.
	if status := post("Authorization", "Bearer "+x.token); status != 200 {
		t.Error("bearer:", status)
	}
	if status, _, _ := x.ask("GET", "/v1/me", "", "Authorization", "Bearer bon_no", "Cookie", sessionCookie+"="+cookie); status != 401 {
		t.Error("a bad token must not fall back to the cookie:", status)
	}
	if status, _, _ := x.ask("GET", "/mcp", "", "Cookie", sessionCookie+"="+cookie); status != 401 {
		t.Error("mcp took the cookie:", status)
	}
	if status, body, _ := x.page("POST", "/mcp", "", cookie); status != 401 {
		t.Error("mcp took the cookie:", status, body)
	}
	if status, body, _ := x.ask("GET", "/mcp?drive=photos", "", "Authorization", "Bearer "+x.token); status != 200 {
		t.Error("mcp:", status, body)
	}

	if status, _, _ := x.ask("DELETE", "/v1/session", "", "Cookie", sessionCookie+"="+cookie); status != 403 {
		t.Error("signing out from another page:", status)
	}
	before, err := x.boss.Tokens(t.Context())
	x.must(err)
	status, body, c = x.page("DELETE", "/v1/session", "", cookie)
	if status != 204 || c == nil || c.MaxAge >= 0 {
		t.Fatal("sign out:", status, body, c)
	}
	after, err := x.boss.Tokens(t.Context())
	x.must(err)
	if len(after) != len(before)-1 {
		t.Error("the browser's token stays:", len(before), len(after))
	}
	if status, _, _ := x.ask("GET", "/v1/me", "", "Cookie", sessionCookie+"="+cookie); status != 401 {
		t.Error("signed out:", status)
	}

	// Revoking the token ends the session.
	cookie = x.browser()
	tokens, err := x.boss.Tokens(t.Context())
	x.must(err)
	for _, token := range tokens {
		if token.Label == "Browser on Mac" {
			_, err = x.boss.RevokeToken(t.Context(), token.ID)
			x.must(err)
		}
	}
	if status, _, _ := x.ask("GET", "/v1/me", "", "Cookie", sessionCookie+"="+cookie); status != 401 {
		t.Error("revoked:", status)
	}
}

func TestPastedToken(t *testing.T) {
	x := open(t)
	status, body, c := x.page("POST", "/v1/session", `{"token":"`+x.token+`"}`, "")
	if status != 204 || c == nil {
		t.Fatal(status, body)
	}
	if status, _, _ := x.page("DELETE", "/v1/session", "", c.Value); status != 204 {
		t.Fatal(status)
	}
	if _, err := x.boss.Me(t.Context()); err != nil {
		t.Error("signing the browser out ended the pasted token:", err)
	}
}

func TestLimitedAccessCannotSignAnyoneIn(t *testing.T) {
	x := open(t)
	ctx := t.Context()
	start, err := client.StartDevice(ctx, x.as(""), "desk")
	x.must(err)
	invite := x.invite(api.Editor)
	for name, req := range map[string]api.TokenRequest{
		"agent":   {Label: "bot", Kind: api.AgentToken},
		"sandbox": {Label: "box", Kind: api.SandboxToken},
		"scoped":  {Label: "one drive", Kind: api.AgentToken, Grants: []api.Grant{{Drive: x.drive.ID, Write: true}}},
	} {
		made, err := x.boss.CreateToken(ctx, req)
		x.must(err)
		cfg := x.as(made.Secret)
		_, linkErr := client.SignInLink(ctx, cfg, 0)
		_, seeErr := client.Device(ctx, cfg, start.UserCode)
		_, joinErr := client.Join(ctx, cfg, invite, "Mallory", "x")
		for what, err := range map[string]error{
			"link": linkErr, "see": seeErr, "approve": client.DecideDevice(ctx, cfg, start.UserCode, true), "join": joinErr,
		} {
			if api.CodeOf(err) != api.CodeForbidden {
				t.Error(name, what, err)
			}
		}
		status, _, c := x.page("POST", "/v1/session", `{"token":"`+made.Secret+`"}`, "")
		if status != 403 || c != nil {
			t.Error(name, "became a browser:", status)
		}
	}
	// A token that does not work never makes a new person.
	if _, err := client.Join(ctx, x.as("bon_gone"), invite, "Ana", "x"); api.CodeOf(err) != api.CodeUnauthorized {
		t.Error(err)
	}
	if _, err := client.PreviewInvite(ctx, x.as(""), invite); err != nil {
		t.Error("the invite was spent:", err)
	}
}

func TestDeviceSignIn(t *testing.T) {
	x := open(t)
	ctx := t.Context()
	start, err := client.StartDevice(ctx, x.as(""), "bonito on studio")
	x.must(err)
	l, err := client.ParseLink(start.URL)
	if err != nil || l.Kind != "device" || l.Code != start.UserCode || start.Interval != 2 {
		t.Fatal(start.URL, l, err)
	}
	result := make(chan error, 1)
	var made api.NewToken
	go func() {
		var err error
		made, err = client.FinishDevice(ctx, x.as(""), start)
		result <- err
	}()
	d, err := client.Device(ctx, x.as(x.token), start.UserCode)
	if err != nil || d.Label != "bonito on studio" || d.Address != "127.0.0.1" {
		t.Fatal(d, err)
	}
	time.Sleep(100 * time.Millisecond)
	select {
	case err := <-result:
		t.Fatal("finished before anyone approved:", err)
	default:
	}
	x.must(client.DecideDevice(ctx, x.as(x.token), start.UserCode, true))
	x.must(<-result)
	me, err := client.New(x.as(made.Secret)).Me(ctx)
	if err != nil || me.Token.Label != "bonito on studio" {
		t.Fatal(me, err)
	}

	no, err := client.StartDevice(ctx, x.as(""), "stranger")
	x.must(err)
	cookie := x.browser()
	if status, body, _ := x.page("POST", "/v1/device/"+no.UserCode, `{"approve":false}`, cookie); status != 204 {
		t.Fatal(status, body)
	}
	if _, err := client.FinishDevice(ctx, x.as(""), no); api.CodeOf(err) != api.CodeForbidden {
		t.Error("refused:", err)
	}

	late, err := client.StartDevice(ctx, x.as(""), "late")
	x.must(err)
	x.pass(10 * time.Minute)
	if _, err := client.FinishDevice(ctx, x.as(""), late); api.CodeOf(err) != api.CodeNotFound {
		t.Error("expired:", err)
	}

	waiting, err := client.StartDevice(ctx, x.as(""), "waiting")
	x.must(err)
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := client.FinishDevice(short, x.as(""), waiting); err != context.DeadlineExceeded {
		t.Error("cancelled:", err)
	}
}

func TestJoin(t *testing.T) {
	x := open(t)
	ctx := t.Context()
	code := x.invite(api.Viewer)
	p, err := client.PreviewInvite(ctx, x.as(""), code)
	if err != nil || p != (api.InvitePreview{Drive: "photos", Role: api.Viewer, By: "Boss", Server: "home"}) {
		t.Fatal(p, err)
	}
	joined, err := client.Join(ctx, x.as(""), code, "Ana", "ana's laptop")
	if err != nil || joined.Token == nil || joined.Drive.ID != x.drive.ID || joined.Drive.Write {
		t.Fatal(joined, err)
	}
	ana := x.as(joined.Token.Secret)
	me, err := client.New(ana).Me(ctx)
	if err != nil || me.User.Name != "Ana" || me.Token.Label != "ana's laptop" {
		t.Fatal(me, err)
	}
	if _, err := client.Join(ctx, x.as(""), code, "Eve", "x"); api.CodeOf(err) != api.CodeNotFound {
		t.Error("used twice:", err)
	}

	// Joining again as Ana raises her, adds a token for the computer and no person.
	again, err := client.Join(ctx, ana, x.invite(api.Editor), "Other name", "ana's desk")
	if err != nil || !again.Drive.Write || again.Token == nil || again.Token.Info.Label != "ana's desk" {
		t.Fatal(again, err)
	}
	// And never lowers.
	again, err = client.Join(ctx, ana, x.invite(api.Viewer), "", "x")
	if err != nil || !again.Drive.Write {
		t.Fatal("lowered:", again, err)
	}
	members, err := x.boss.Members(ctx, "photos")
	if err != nil || len(members) != 2 {
		t.Fatal(members, err)
	}

	// A browser that is signed in adds its person, and keeps the session it has.
	before, err := x.boss.Tokens(ctx)
	x.must(err)
	cookie := x.browser()
	status, body, c := x.page("POST", "/v1/join", `{"code":"`+x.invite(api.Viewer)+`","name":"Nobody"}`, cookie)
	if status != 200 || c != nil || strings.Contains(body, `"token":{`) {
		t.Fatal(status, body, c)
	}
	after, err := x.boss.Tokens(ctx)
	x.must(err)
	if len(after) != len(before)+1 {
		t.Error("a token nobody holds:", len(before), len(after))
	}
	if status, _, _ := x.ask("POST", "/v1/join", `{"code":"x","name":"Eve"}`, "Cookie", sessionCookie+"="+cookie); status != 403 {
		t.Error("another page joined with the cookie:", status)
	}

	// A new person in a browser gets a session and no token.
	status, body, c = x.page("POST", "/v1/join", `{"code":"`+x.invite(api.Editor)+`","name":"Bo"}`, "")
	if status != 200 || c == nil || strings.Contains(body, "secret") {
		t.Fatal(status, body, c)
	}
	if status, body, _ := x.ask("GET", "/v1/me", "", "Cookie", sessionCookie+"="+c.Value); status != 200 || !strings.Contains(body, `"Bo"`) {
		t.Error(status, body)
	}

	old := x.invite(api.Editor)
	x.pass(7 * 24 * time.Hour)
	if _, err := client.Join(ctx, x.as(""), old, "Cy", "x"); api.CodeOf(err) != api.CodeNotFound {
		t.Error("expired:", err)
	}

	// The invite ends when its maker no longer owns the drive.
	x.must(x.boss.SetMember(ctx, "photos", me.User.ID, api.Owner))
	stale := x.invite(api.Editor)
	boss, err := x.boss.Me(ctx)
	x.must(err)
	x.must(client.New(ana).SetMember(ctx, x.drive.ID, boss.User.ID, api.Editor))
	if _, err := client.PreviewInvite(ctx, x.as(""), stale); api.CodeOf(err) != api.CodeNotFound {
		t.Error("preview:", err)
	}
	if _, err := client.Join(ctx, x.as(""), stale, "Cy", "x"); api.CodeOf(err) != api.CodeNotFound {
		t.Error("join:", err)
	}
}

func TestJoinRace(t *testing.T) {
	x := open(t)
	code := x.invite(api.Editor)
	var won atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, err := client.Join(t.Context(), x.as(""), code, "Ana", "x")
			switch {
			case err == nil:
				won.Add(1)
			case api.CodeOf(err) == api.CodeNotFound:
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	members, err := x.boss.Members(t.Context(), "photos")
	if x.must(err); won.Load() != 1 || len(members) != 2 {
		t.Error("winners:", won.Load(), "members:", len(members))
	}
}

func TestInProcessInvitesAreLinks(t *testing.T) {
	x := open(t)
	x.s.SetPlace(Place{URL: "https://192.0.2.1:7421/", Fingerprint: strings.Repeat("f", 52)})
	a, err := x.s.Account(x.token)
	x.must(err)
	i, err := a.CreateInvite(t.Context(), "photos", api.Viewer, 0)
	x.must(err)
	l, err := client.ParseLink(i.URL)
	if err != nil || l.URL != "https://192.0.2.1:7421" || l.Kind != "join" || l.Fingerprint != strings.Repeat("f", 52) {
		t.Fatal(i.URL, l, err)
	}
}

func TestRateAndSize(t *testing.T) {
	x := open(t)
	now := time.Now()
	x.still.Store(&now) // on a slow computer, a clock that runs lets the next one in
	var status int
	var body string
	for range burst {
		status, body, _ = x.ask("POST", "/v1/join/preview", `{"code":"no"}`)
		if status != 404 {
			t.Fatal(status, body)
		}
	}
	r, err := http.Post(x.url+"/v1/device", "application/json", strings.NewReader(`{"label":"a"}`))
	x.must(err)
	r.Body.Close()
	if r.StatusCode != 429 || r.Header.Get("Retry-After") != "1" {
		t.Error(r.Status, r.Header.Get("Retry-After"))
	}
	if _, err := client.PreviewInvite(t.Context(), x.as(""), "no"); api.CodeOf(err) != api.CodeRateLimited {
		t.Error(err)
	}
	// Someone who is signed in is not held back.
	if _, err := x.boss.Me(t.Context()); err != nil {
		t.Error(err)
	}
	x.pass(time.Minute)
	big := `{"code":"` + strings.Repeat("a", maxSignIn) + `"}`
	for _, path := range []string{"/v1/session", "/v1/device", "/v1/device/token", "/v1/join/preview", "/v1/join"} {
		if status, _, _ := x.ask("POST", path, big); status != 413 {
			t.Error(path, status)
		}
	}
}

func TestLimiterStaysSmall(t *testing.T) {
	var l limiter
	now := time.Now()
	for i := range maxAddresses + 100 {
		l.wait(strings.Repeat("a", 1+i%7)+time.Duration(i).String(), now)
	}
	if len(l.by) > maxAddresses {
		t.Error(len(l.by))
	}
}

func TestRebinding(t *testing.T) {
	x := open(t)
	cookie := x.browser()
	x.s.SetPlace(Place{URL: "https://drive.example.com"})
	for host, ok := range map[string]bool{
		"127.0.0.1:7420": true, "[::1]:7420": true, "192.168.1.4": true, "localhost:7420": true,
		"studio.local": true, "drive.example.com": true, "DRIVE.example.com:443": true,
		"evil.example": false, "drive.example.com.evil.example": false, "localhost.evil.example:7420": false,
	} {
		x.pass(time.Minute)
		status, body, _ := x.ask("GET", "/v1/me", "", "Cookie", sessionCookie+"="+cookie, "Host", host)
		if (status == 200) != ok {
			t.Error("cookie", host, status, body)
		}
		status, body, _ = x.ask("POST", "/v1/device", `{"label":"a"}`, "Host", host)
		if (status != 403) != ok {
			t.Error("signed out", host, status, body)
		}
		if !ok && !strings.Contains(body, "drive.example.com") {
			t.Error("says where to go:", body)
		}
	}
	// A token is proof enough, whatever name the server was reached by.
	if status, _, _ := x.ask("GET", "/v1/me", "", "Authorization", "Bearer "+x.token, "Host", "evil.example"); status != 200 {
		t.Error(status)
	}
}

func TestSecretsStayOutOfLogsAndErrors(t *testing.T) {
	x := open(t)
	ctx := t.Context()
	invite := x.invite(api.Editor)
	signin := x.signInCode()
	start, err := client.StartDevice(ctx, x.as(""), "desk")
	x.must(err)
	cookie := x.browser()

	// Every flow once while it works.
	other := x.invite(api.Viewer)
	_, err = client.PreviewInvite(ctx, x.as(""), other)
	x.must(err)
	joined, err := client.Join(ctx, x.as(""), other, "Bo", "x")
	x.must(err)
	spent := x.signInCode()
	redeemed, err := client.Redeem(ctx, x.as(""), spent, "x")
	x.must(err)
	x.must(client.DecideDevice(ctx, x.as(x.token), start.UserCode, true))
	polled, err := client.FinishDevice(ctx, x.as(""), start)
	x.must(err)

	var said []string
	try := func(err error) {
		t.Helper()
		if err == nil {
			t.Fatal("expected a refusal")
		}
		said = append(said, err.Error())
	}
	_, err = client.Redeem(ctx, client.Config{URL: "http://127.0.0.1:1", Patience: -1}, signin, "x")
	try(err)
	_, err = client.Redeem(ctx, x.as(""), signin, "")
	try(err)
	_, err = client.Join(ctx, x.as("bon_wrong"+x.token), invite, "Ana", "x")
	try(err)
	x.s.Store.Close() // every store call now fails
	_, err = client.Join(ctx, x.as(""), invite, "Ana", "x")
	try(err)
	for _, path := range []string{"/v1/join", "/v1/session", "/v1/device/token"} {
		_, body, _ := x.ask("POST", path, `{"code":"`+invite+`","device_code":"`+start.DeviceCode+`"`)
		said = append(said, body)
	}
	all := strings.Join(said, "\n") + x.logs.String()
	for name, secret := range map[string]string{
		"invite": invite, "sign-in": signin, "device": start.DeviceCode, "user code": start.UserCode, "cookie": cookie, "token": x.token,
		"spent invite": other, "spent sign-in": spent, "joined token": joined.Token.Secret, "redeemed token": redeemed.Secret, "device token": polled.Secret,
	} {
		if strings.Contains(all, secret) {
			t.Error(name, "shows in", all)
		}
	}
}
