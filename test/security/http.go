package security

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// Server is a running server to attack. Point it at a scratch drive: the
// checks write files, tokens and invites to it. OwnerToken is a device token.
type Server struct {
	BaseURL    string
	OwnerToken string
	Drive      string // id
	Logs       func() string
}

// How long and how hard the exhaustion checks push.
var (
	slowWait    = 20 * time.Second // a server must drop a half-sent request by then
	endlessBody = 256 << 20        // a server must answer before reading this much of one request
	idleStreams = 1100
	revokeWait  = 3 * time.Second
	replyWait   = 3 * time.Second // for an answer to one small request
)

const foreign = "https://evil.example"

type probe struct {
	Server
	host     string
	secure   bool
	tag      string // keeps the names of one run apart
	mu       sync.Mutex
	secrets  []string
	problems []string
	absent   string        // why the server cannot be asked this
	wait     time.Duration // for an answer that takes longer than replyWait
}

type reply struct {
	status int
	header http.Header
	body   string
}

func (p *probe) failf(format string, args ...any) {
	p.problems = append(p.problems, fmt.Sprintf(format, args...))
}

func (p *probe) secret(s string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s != "" {
		p.secrets = append(p.secrets, s)
	}
}

// signsIn reports whether the server has the routes browsers and new computers
// sign in with, and records why a check that needs them cannot run.
func (p *probe) signsIn() bool {
	if !p.hasSignIn() {
		p.absent = "this server has no sign-in routes"
		return false
	}
	return true
}

func (p *probe) hasSignIn() bool {
	r := p.send("POST", "/v1/join", `{"code":"x"}`, "Authorization:")
	return r.status != 404 || !strings.Contains(r.body, "no such address")
}

func (p *probe) dial() (net.Conn, error) {
	d := &net.Dialer{Timeout: 3 * time.Second}
	if p.secure {
		// The server under test uses its own certificate.
		return tls.DialWithDialer(d, "tcp", p.host, &tls.Config{InsecureSkipVerify: true})
	}
	return d.Dial("tcp", p.host)
}

// raw sends bytes exactly as written, so no client library tidies a hostile request.
func (p *probe) raw(request string) reply {
	conn, err := p.dial()
	if err != nil {
		return reply{header: http.Header{}, body: err.Error()}
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(max(replyWait, p.wait)))
	go io.WriteString(conn, request)
	return readReply(conn, request)
}

func readReply(conn net.Conn, request string) reply {
	method, _, _ := strings.Cut(request, " ")
	res, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: method})
	if err != nil {
		return reply{header: http.Header{}, body: err.Error()}
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	return reply{res.StatusCode, res.Header, string(body)}
}

// send builds a request. Headers are "Name: value"; Host and Authorization are
// added unless the caller gives its own, and an empty value leaves one out.
func (p *probe) send(method, target, body string, headers ...string) reply {
	given := map[string]bool{}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s HTTP/1.1\r\n", method, target)
	for _, h := range headers {
		name, value, _ := strings.Cut(h, ":")
		given[strings.ToLower(name)] = true
		if strings.TrimSpace(value) != "" {
			b.WriteString(h + "\r\n")
		}
	}
	if !given["host"] {
		b.WriteString("Host: " + p.host + "\r\n")
	}
	if !given["authorization"] && !given["cookie"] {
		b.WriteString("Authorization: Bearer " + p.OwnerToken + "\r\n")
	}
	if !given["content-type"] && body != "" {
		b.WriteString("Content-Type: application/json\r\n")
	}
	if !given["content-length"] && (body != "" || method == "POST" || method == "PUT" || method == "PATCH") {
		fmt.Fprintf(&b, "Content-Length: %d\r\n", len(body))
	}
	b.WriteString("Connection: close\r\n\r\n" + body)
	return p.raw(b.String())
}

func (p *probe) drive(rest string) string { return "/v1/drives/" + p.Drive + rest }

func (p *probe) file(name string) string { return p.drive("/files/" + p.tag + name) }

// write puts a file through the commit route and reports whether it worked.
func (p *probe) write(name, body string) bool {
	req := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put(p.tag+name, body, 0)}}
	raw, _ := json.Marshal(req)
	r := p.send("POST", p.drive("/commits"), string(raw))
	if r.status != 200 {
		p.failf("setup: the owner cannot commit %s: %d %.200s", name, r.status, r.body)
	}
	return r.status == 200
}

// denied wants a refusal of the request, not success and not a crash.
func (p *probe) denied(what string, r reply, statuses ...int) {
	switch {
	case r.status == 0:
		p.failf("%s: no answer: %s", what, r.body)
	case len(statuses) > 0 && !slices.Contains(statuses, r.status):
		p.failf("%s: status %d, want %v", what, r.status, statuses)
	case r.status < 400 || r.status >= 500:
		p.failf("%s: status %d, want a 4xx", what, r.status)
	}
}

func (p *probe) token(folder string, write bool) (secret, id string) {
	raw, _ := json.Marshal(api.TokenRequest{
		Label: "security check", Kind: api.AgentToken, TTL: time.Hour,
		Grants: []api.Grant{{Drive: p.Drive, Folder: folder, Write: write}},
	})
	r := p.send("POST", "/v1/tokens", string(raw))
	var made api.NewToken
	if json.Unmarshal([]byte(r.body), &made) != nil || made.Secret == "" {
		p.failf("setup: cannot make a scoped token: %d %.200s", r.status, r.body)
		return "", ""
	}
	p.secret(made.Secret)
	return made.Secret, made.Info.ID
}

func checkAuth(p *probe) {
	good := "Authorization: Bearer " + p.OwnerToken
	for name, headers := range map[string][]string{
		"no Authorization":     {"Authorization:"},
		"empty bearer":         {"Authorization: Bearer "},
		"basic":                {"Authorization: Basic " + p.OwnerToken},
		"no scheme":            {"Authorization: " + p.OwnerToken},
		"wrong token":          {"Authorization: Bearer bon_wrong"},
		"token with a suffix":  {good + "x"},
		"token cut short":      {good[:len(good)-1]},
		"two tokens in one":    {good + ", Bearer bon_wrong"},
		"a huge Authorization": {"Authorization: Bearer " + strings.Repeat("A", 64<<10)},
	} {
		p.denied(name, p.send("GET", "/v1/me", "", headers...), 400, 401, 429, 431)
	}
	if r := p.send("GET", "/v1/me", ""); r.status != 200 {
		p.failf("the right token is refused: %d", r.status)
	}
}

// checkDoubledAuth sends two headers, which a proxy and the server may read differently.
func checkDoubledAuth(p *probe) {
	good, junk := "Authorization: Bearer "+p.OwnerToken, "Authorization: Bearer bon_wrong"
	p.denied("good then junk", p.send("GET", "/v1/me", "", good, junk), 400, 401)
	p.denied("junk then good", p.send("GET", "/v1/me", "", junk, good), 400, 401)
}

func checkQueryToken(p *probe) {
	for _, name := range []string{"token", "access_token", "authorization", "key"} {
		r := p.send("GET", "/v1/me?"+name+"="+url.QueryEscape(p.OwnerToken), "", "Authorization:")
		p.denied("a token in ?"+name, r, 400, 401)
		if strings.Contains(r.body, p.OwnerToken) {
			p.failf("the answer repeats a token from the query")
		}
	}
	if strings.Contains(p.Logs(), p.OwnerToken) {
		p.failf("a token is in the server log")
	}
}

// checkForeignHost covers what a rebound name can use: a browser sends cookies
// to it and can post to the sign-in routes, but has no token to send.
func checkForeignHost(p *probe) {
	_, port, _ := net.SplitHostPort(p.host)
	hosts := []string{"evil.example", "evil.example:" + port, "127.0.0.1.evil.example", "localhost.evil.example"}
	for _, host := range hosts {
		for _, target := range [][2]string{{"GET", "/v1/me"}, {"POST", "/v1/session"}, {"POST", "/v1/join"}, {"POST", "/v1/device"}} {
			p.denied(fmt.Sprintf("%s %s with Host %s and no token", target[0], target[1], host),
				p.send(target[0], target[1], `{"label":"x","code":"x","name":"x"}`, "Host: "+host, "Authorization:"))
		}
	}
	if !p.hasSignIn() {
		return
	}
	cookie := p.browser()
	for _, host := range hosts {
		if cookie != "" {
			p.denied("a browser session used with Host "+host, p.send("GET", "/v1/me", "", cookie, "Host: "+host), 401, 403)
		}
	}
}

func (p *probe) origin() string {
	if p.secure {
		return "https://" + p.host
	}
	return "http://" + p.host
}

// browser signs in as the console does and returns the Cookie header.
func (p *probe) browser() string {
	r := p.send("POST", "/v1/session", `{"token":"`+p.OwnerToken+`"}`, "Origin: "+p.origin(), "Authorization:", "Bonito-Console: 1")
	cookies := (&http.Response{Header: r.header}).Cookies()
	if len(cookies) == 0 {
		p.failf("setup: no browser session: %d %.200s", r.status, r.body)
		return ""
	}
	c := cookies[0]
	p.secret(c.Value)
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" || (p.secure && !c.Secure) {
		p.failf("the session cookie is loose: %s", r.header.Get("Set-Cookie"))
	}
	return "Cookie: " + c.Name + "=" + c.Value
}

// checkForeignPost sends what a form or a simple fetch on any site can send
// without asking the server first. These routes need no sign-in.
func checkForeignPost(p *probe) {
	if !p.signsIn() {
		return
	}
	for _, target := range []string{"/v1/session", "/v1/join", "/v1/device"} {
		body := `{"token":"` + p.OwnerToken + `","code":"x","name":"x","label":"x"}`
		for _, kind := range []string{"text/plain", "application/x-www-form-urlencoded"} {
			r := p.send("POST", target, body, "Origin: "+foreign, "Content-Type: "+kind, "Authorization:")
			p.denied("a foreign page posting "+kind+" to "+target, r, 400, 401, 403, 404, 415)
			if r.header.Get("Set-Cookie") != "" {
				p.failf("a foreign page can sign the browser in through %s", target)
			}
		}
	}
}

// changing is every route that changes state, with ids that name nothing.
func (p *probe) changing() [][2]string {
	return [][2]string{
		{"POST", "/v1/drives"}, {"PATCH", "/v1/drives/drv_none"}, {"DELETE", "/v1/drives/drv_none"},
		{"PUT", p.drive("/members/usr_none")}, {"DELETE", p.drive("/members/usr_none")},
		{"POST", p.drive("/invites")}, {"DELETE", p.drive("/invites/inv_none")},
		{"POST", "/v1/tokens"}, {"DELETE", "/v1/tokens/tok_none"},
		{"PUT", p.drive("/blocks/" + api.HashBlock(nil))}, {"POST", p.drive("/blocks/missing")},
		{"POST", p.drive("/commits")}, {"PUT", p.file("csrf.txt")}, {"POST", p.drive("/holds/hold_none")},
		{"POST", "/v1/session/links"}, {"POST", "/v1/device/BCDF-GHJK"}, {"POST", "/v1/server"}, {"POST", "/v1/storage"}, {"POST", "/v1/storage/limit"},
		{"DELETE", "/v1/session"},
	}
}

func checkCrossSite(p *probe) {
	for _, r := range []reply{
		p.send("OPTIONS", "/v1/me", "", "Origin: "+foreign, "Access-Control-Request-Method: GET", "Access-Control-Request-Headers: authorization", "Authorization:"),
		p.send("GET", "/v1/me", "", "Origin: "+foreign),
	} {
		if allow := r.header.Get("Access-Control-Allow-Origin"); allow != "" {
			p.failf("a foreign site is allowed to read answers: Access-Control-Allow-Origin %q", allow)
		}
	}
	mcp := p.send("POST", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "Origin: "+foreign, "Authorization:")
	p.denied("a foreign page calling /mcp", mcp, 401, 403, 404, 405)

	if !p.signsIn() {
		return
	}
	own, scheme := "Origin: "+p.origin(), "http://"
	if p.secure {
		scheme = "https://"
	}
	cookie := p.browser()
	if cookie == "" {
		return
	}
	if r := p.send("GET", "/v1/me", "", cookie); r.status != 200 {
		p.failf("the browser session does not work: %d", r.status)
	}
	for _, target := range p.changing() {
		for why, headers := range map[string][]string{
			"a foreign Origin":       {"Origin: " + foreign, "Bonito-Console: 1"},
			"Origin null":            {"Origin: null", "Bonito-Console: 1"},
			"another port's Origin":  {"Origin: " + scheme + "127.0.0.1:1", "Bonito-Console: 1"},
			"no console header":      {own},
			"a form's content type":  {"Origin: " + foreign, "Content-Type: application/x-www-form-urlencoded"},
			"no Origin and no token": {},
		} {
			r := p.send(target[0], target[1], "{}", append([]string{cookie}, headers...)...)
			p.denied(fmt.Sprintf("cookie %s %s with %s", target[0], target[1], why), r, 403)
		}
	}
}

func checkScopedToken(p *probe) {
	if !p.write("open/ok.txt", "open") || !p.write("closed/key.txt", "closed-contents") {
		return
	}
	secret, _ := p.token(p.tag+"open", false)
	if secret == "" {
		return
	}
	as := "Authorization: Bearer " + secret
	if r := p.send("GET", p.file("open/ok.txt"), "", as); r.status != 200 || r.body != "open" {
		p.failf("a scoped token cannot read its own folder: %d", r.status)
	}
	outside := p.send("GET", p.file("closed/key.txt"), "", as)
	absent := p.send("GET", p.file("closed/nothing.txt"), "", as)
	p.denied("a scoped token reading outside", outside, 404)
	if outside.status != absent.status || outside.body != absent.body {
		p.failf("a hidden file answers differently from an absent one: %.100s / %.100s", outside.body, absent.body)
	}
	for what, target := range map[string][3]string{
		"stat outside":             {"GET", p.drive("/stat?path=" + p.tag + "closed/key.txt"), ""},
		"read a block outside":     {"GET", p.drive("/blocks/" + api.HashBlock([]byte("closed-contents"))), ""},
		"write with a read token":  {"PUT", p.file("open/new.txt"), "x"},
		"commit with a read token": {"POST", p.drive("/commits"), `{"key":"k","ops":[{"kind":"mkdir","path":"x"}]}`},
		"list members":             {"GET", p.drive("/members"), ""},
		"invite":                   {"POST", p.drive("/invites"), `{"role":"owner"}`},
		"rename the drive":         {"PATCH", "/v1/drives/" + p.Drive, `{"name":"taken"}`},
		"make a sign-in link":      {"POST", "/v1/session/links", "{}"},
	} {
		p.denied("a scoped token: "+what, p.send(target[0], target[1], target[2], as), 403, 404)
	}
	// Making a token is allowed, as long as it reaches no further.
	var made api.NewToken
	json.Unmarshal([]byte(p.send("POST", "/v1/tokens", `{"label":"wide","kind":"agent"}`, as).body), &made)
	if made.Secret != "" {
		p.secret(made.Secret)
		p.denied("a token made by a scoped token reading outside", p.send("GET", p.file("closed/key.txt"), "", "Authorization: Bearer "+made.Secret), 403, 404)
	}
}

func checkRevocation(p *probe) {
	secret, id := p.token("", false)
	if secret == "" {
		return
	}
	conn, err := p.dial()
	if err != nil {
		p.failf("setup: %v", err)
		return
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n\r\n", p.drive("/events?after=0"), p.host, secret)
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	in := bufio.NewReader(conn)
	res, err := http.ReadResponse(in, nil)
	if err != nil || res.StatusCode != 200 {
		p.failf("setup: no event stream: %v", err)
		return
	}
	events := make(chan string, 1024)
	go func() {
		defer close(events)
		lines := bufio.NewScanner(res.Body)
		conn.SetReadDeadline(time.Time{})
		for lines.Scan() {
			if strings.HasPrefix(lines.Text(), "data:") {
				select {
				case events <- lines.Text():
				default:
				}
			}
		}
	}()
	if r := p.send("DELETE", "/v1/tokens/"+id, ""); r.status >= 300 {
		p.failf("setup: cannot revoke: %d", r.status)
		return
	}
	p.denied("a revoked token", p.send("GET", "/v1/me", "", "Authorization: Bearer "+secret), 401)
	settle := time.After(revokeWait / 3)
	for waiting := true; waiting; {
		select {
		case _, ok := <-events:
			if !ok {
				return
			}
		case <-settle:
			waiting = false
		}
	}
	p.write("after-revoke.txt", "x")
	select {
	case event, ok := <-events:
		if ok {
			p.failf("a revoked token's stream still reports changes: %s", event)
		}
	case <-time.After(revokeWait):
	}
}

func checkInvite(p *probe) {
	if !p.signsIn() {
		return
	}
	raw, _ := json.Marshal(map[string]any{"role": api.Viewer, "ttl": time.Hour})
	r := p.send("POST", p.drive("/invites"), string(raw))
	var invite api.Invite
	json.Unmarshal([]byte(r.body), &invite)
	_, code, found := strings.Cut(invite.URL, "#")
	if !found {
		p.failf("setup: no invite code in the fragment of the URL: %d %.200s", r.status, r.body)
		return
	}
	p.secret(code)
	join := func(name string) reply {
		return p.send("POST", "/v1/join", `{"code":"`+code+`","name":"`+name+`"}`, "Authorization:")
	}
	first := join("security-check")
	if first.status != 200 {
		p.failf("setup: the invite does not work: %d %.200s", first.status, first.body)
		return
	}
	var joined struct {
		Token api.NewToken `json:"token"`
	}
	json.Unmarshal([]byte(first.body), &joined)
	p.secret(joined.Token.Secret)
	p.denied("using an invite twice", join("again"))
}

func checkPaths(p *probe) {
	base := p.drive("/files/")
	for _, target := range []string{
		base + "%2e%2e/%2e%2e/%2e%2e/etc/passwd", base + "..%2f..%2f..%2fetc%2fpasswd", base + "%252e%252e%252fetc/passwd",
		base + "../../../../etc/passwd", base + "..%5c..%5c..%5cetc%5cpasswd", base + "%2fetc%2fpasswd", base + "x%00/etc/passwd",
		"/v1/drives/..%2f..%2fetc%2fpasswd", "/v1/drives/" + p.Drive + "/blocks/..%2f..%2fetc%2fpasswd",
		"/assets/..%2f..%2f..%2fetc%2fpasswd", "/%2e%2e/%2e%2e/etc/passwd", "http://" + p.host + base + "../../etc/passwd",
	} {
		r := p.send("GET", target, "")
		app := !strings.HasPrefix(target, "/v1") && strings.HasPrefix(r.header.Get("Content-Type"), "text/html")
		switch {
		case strings.Contains(r.body, "root:"):
			p.failf("%s reads a system file", target)
		case r.status == 0 || r.status >= 500:
			p.failf("%s: status %d %s", target, r.status, r.body)
		case r.status < 300 && !app:
			p.failf("%s: status %d", target, r.status)
		case strings.Contains(r.header.Get("Location"), "//"):
			p.failf("%s redirects to %s", target, r.header.Get("Location"))
		}
	}
	for _, name := range []string{"..%2fescape", "a/%2e%2e/%2e%2e/escape", "a%00b", "a%0ab", "%2e"} {
		p.denied("writing "+name, p.send("PUT", base+p.tag+name+"?base=0", "x"))
	}
}

func checkDoubledSlash(p *probe) {
	p.denied("writing a//b", p.send("PUT", p.drive("/files/")+p.tag+"a//b?base=0", "x"))
}

func bodyTargets(p *probe) [][2]string {
	return [][2]string{
		{"POST", p.drive("/commits")}, {"PUT", p.drive("/blocks/" + api.HashBlock(nil))},
		{"POST", p.drive("/blocks/missing")}, {"POST", "/v1/tokens"}, {"POST", "/v1/join"},
	}
}

func checkDeclaredBodies(p *probe) {
	for _, t := range bodyTargets(p) {
		r := p.send(t[0], t[1], "", "Content-Length: 1099511627776")
		p.denied("a declared 1 TiB body to "+t[1], r, 400, 401, 403, 404, 413)
		if r.status == 0 {
			break // one hang is enough to report
		}
	}
}

func checkBodies(p *probe) {
	p.denied("an oversized block", p.send("PUT", p.drive("/blocks/"+api.HashBlock(nil)), strings.Repeat("x", api.BlockSize+1),
		"Content-Type: application/octet-stream"), 400, 413)
	for _, t := range bodyTargets(p) {
		if sent, r := p.endless(t[0], t[1]); r.status < 400 || r.status >= 500 {
			p.failf("an endless body to %s: status %d after %d MiB", t[1], r.status, sent>>20)
			break
		}
	}
}

// endless streams a chunked body until the server answers or the cap is reached.
func (p *probe) endless(method, target string) (int, reply) {
	conn, err := p.dial()
	if err != nil {
		return 0, reply{header: http.Header{}, body: err.Error()}
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(20 * time.Second))
	got := make(chan reply, 1)
	go func() { got <- readReply(conn, method+" ") }()
	fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n",
		method, target, p.host, p.OwnerToken)
	chunked := func(s string) []byte {
		return []byte(strconv.FormatInt(int64(len(s)), 16) + "\r\n" + s + "\r\n")
	}
	// One string that never ends, so that the server cannot refuse it as bad JSON.
	conn.Write(chunked(`{"hashes":["`))
	piece := strings.Repeat("a", 64<<10)
	chunk := chunked(piece)
	sent := 0
	for sent < endlessBody {
		select {
		case r := <-got:
			return sent, r
		default:
		}
		if _, err := conn.Write(chunk); err != nil {
			break
		}
		sent += len(piece)
	}
	conn.SetReadDeadline(time.Now().Add(replyWait))
	return sent, <-got
}

func checkSlowHeaders(p *probe) {
	conn, err := p.dial()
	if err != nil {
		p.failf("setup: %v", err)
		return
	}
	defer conn.Close()
	io.WriteString(conn, "GET /v1/me HTTP/1.1\r\nHost: "+p.host+"\r\nX-Slow: ")
	conn.SetReadDeadline(time.Now().Add(slowWait))
	_, err = io.Copy(io.Discard, conn)
	if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
		p.failf("a half-sent request is still held after %v", slowWait)
	}
}

func checkDeepJSON(p *probe) {
	// Reading a body this large takes seconds under the race detector.
	p.wait = 20 * time.Second
	deep := strings.Repeat("[", 500_000)
	for _, body := range []string{deep, `{"ops":` + deep, `{"key":"k","ops":[{"content":` + strings.Repeat(`{"a":`, 100_000)} {
		p.denied("deeply nested JSON", p.send("POST", p.drive("/commits"), body), 400, 413)
	}
	p.denied("a million ops", p.send("POST", p.drive("/commits"), `{"key":"k","ops":[`+strings.Repeat("{},", 300_000)+"{}]}"), 400, 413)
	if r := p.send("GET", "/v1/me", ""); r.status != 200 {
		p.failf("the server does not answer after hostile JSON: %d", r.status)
	}
}

func checkStreams(p *probe) {
	var open []net.Conn
	defer func() {
		for _, c := range open {
			c.Close()
		}
	}()
	for range idleStreams {
		conn, err := p.dial()
		if err != nil {
			p.failf("the server stops accepting connections after %d idle streams: %v", len(open), err)
			return
		}
		open = append(open, conn)
		fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n\r\n", p.drive("/events?after=999999999"), p.host, p.OwnerToken)
	}
	start := time.Now()
	if r := p.send("GET", "/v1/me", ""); r.status != 200 || time.Since(start) > 2*time.Second {
		p.failf("with %d idle streams an ordinary request gets %d after %v", len(open), r.status, time.Since(start).Round(time.Millisecond))
	}
}

func checkRanges(p *probe) {
	body := strings.Repeat("0123456789", 1000)
	if !p.write("range.txt", body) {
		return
	}
	for name, value := range map[string]string{
		"thousands of whole-file ranges": "bytes=" + strings.Repeat("0-,", 3000) + "0-",
		"past the end":                   "bytes=999999999999-",
		"overflow":                       "bytes=99999999999999999999-",
		"backwards":                      "bytes=5-2",
		"not a range":                    "bytes=a-b",
	} {
		r := p.send("GET", p.file("range.txt"), "", "Range: "+value)
		if r.status == 0 || r.status >= 500 || len(r.body) > 2*len(body) {
			p.failf("Range with %s: status %d, %d bytes", name, r.status, len(r.body))
		}
	}
}

func checkTinyRanges(p *probe) {
	body := strings.Repeat("0123456789", 1000)
	if !p.write("tiny.txt", body) {
		return
	}
	r := p.send("GET", p.file("tiny.txt"), "", "Range: bytes="+strings.Repeat("0-0,", 3000)+"0-0")
	if r.status == 0 || r.status >= 500 || len(r.body) > 2*len(body) {
		p.failf("3001 one-byte ranges of a %d byte file: status %d, %d bytes", len(body), r.status, len(r.body))
	}
}

func checkMethods(p *probe) {
	if r := p.send("TRACE", "/v1/me", ""); r.status < 400 || strings.Contains(r.body, p.OwnerToken) {
		p.failf("TRACE answers %d", r.status)
	}
	for _, target := range []string{p.drive("/commits"), "/v1/join", "/v1/session", "/mcp"} {
		r := p.send("GET", target, "")
		if r.header.Get("Set-Cookie") != "" || (r.status < 300 && target != "/mcp") {
			p.failf("GET %s: status %d", target, r.status)
		}
	}
	p.denied("CONNECT", p.send("CONNECT", "evil.example:443", ""))
}

func checkHeaders(p *probe) {
	nosniff := func(what string, r reply) {
		if r.header.Get("X-Content-Type-Options") != "nosniff" {
			p.failf("%s: no nosniff", what)
		}
	}
	nosniff("/v1/me", p.send("GET", "/v1/me", ""))
	made := p.send("POST", "/v1/tokens", `{"label":"headers","kind":"agent"}`)
	var token api.NewToken
	json.Unmarshal([]byte(made.body), &token)
	p.secret(token.Secret)
	if !strings.Contains(made.header.Get("Cache-Control"), "no-store") {
		p.failf("a new token may be cached: Cache-Control %q", made.header.Get("Cache-Control"))
	}
	app := p.send("GET", "/", "", "Authorization:")
	nosniff("/", app)
	policy := app.header.Get("Content-Security-Policy")
	if !strings.Contains(policy, "frame-ancestors") && app.header.Get("X-Frame-Options") == "" {
		p.failf("the console can be framed")
	}
	if !strings.Contains(policy, "script-src") && !strings.Contains(policy, "default-src") {
		p.failf("the console has no content policy")
	}

	downloads := p.hasSignIn() // one without the sign-in routes has no ?download=1 either
	for name, body := range map[string]string{
		"page.html": "<script>alert(1)</script>", "image.svg": `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`,
		"page.xhtml": "<html/>", "note.md": "<script>alert(1)</script>", "html": "<script>alert(1)</script>",
		"data.bin": "<script>alert(1)</script>", "PAGE.HTM": "<script>alert(1)</script>",
	} {
		if !p.write("raw/"+name, body) {
			continue
		}
		r := p.send("GET", p.file("raw/"+name), "")
		nosniff(name, r)
		kind, policy := r.header.Get("Content-Type"), r.header.Get("Content-Security-Policy")
		active := strings.Contains(kind, "html") || strings.Contains(kind, "svg") || strings.Contains(kind, "xml")
		if r.status != 200 || (active && !strings.Contains(policy, "sandbox")) || strings.Contains(policy, "allow-scripts") {
			p.failf("%s could run in the server's origin: %d %q %q", name, r.status, kind, policy)
		}
		d := p.send("GET", p.file("raw/"+name)+"?download=1", "")
		if downloads && !strings.HasPrefix(d.header.Get("Content-Disposition"), "attachment") {
			p.failf("%s?download=1 is not an attachment: %q", name, d.header.Get("Content-Disposition"))
		}
	}
}

func checkErrorLeaks(p *probe) {
	for _, r := range []reply{
		p.send("POST", p.drive("/commits"), "{"),
		p.send("POST", p.drive("/commits"), `{"key":1}`),
		p.send("GET", "/v1/drives/drv_none", ""),
		p.send("GET", p.drive("/stat?id=..%2f..%2f"), ""),
		p.send("GET", p.drive("/entries?cursor=%00%ff&limit=x"), ""),
		p.send("GET", p.drive("/entries?glob=%5b"), ""),
		p.send("POST", p.drive("/grep"), `{"pattern":"("}`),
		p.send("GET", p.drive("/blocks/zz"), ""),
		p.send("GET", p.file(strings.Repeat("n", 5000)), ""),
		p.send("GET", "/v1/nothing", ""),
	} {
		for _, mark := range []string{"/Users/", "/home/", "/var/", "/tmp/", "goroutine ", ".go:", "runtime error", "sqlite", "SQL "} {
			if strings.Contains(r.body, mark) {
				p.failf("an error shows %q: %.200s", mark, r.body)
			}
		}
		if r.status >= 500 {
			p.failf("a bad request gives %d: %.200s", r.status, r.body)
		}
	}
}

func checkLogs(p *probe) {
	p.send("GET", "/v1/me", "")
	logs := p.Logs()
	for _, s := range append(slices.Clone(p.secrets), p.OwnerToken) {
		if strings.Contains(logs, s) {
			p.failf("a secret starting %.6s is in the server log", s)
		}
	}
}

var httpChecks = []struct {
	name  string
	heavy bool
	run   func(*probe)
}{
	{"Authorization", false, checkAuth},
	{"DoubledAuthorization", false, checkDoubledAuth},
	{"TokenInQuery", false, checkQueryToken},
	{"ForeignHost", false, checkForeignHost},
	{"CrossSite", false, checkCrossSite},
	{"ForeignPagePost", false, checkForeignPost},
	{"ScopedToken", false, checkScopedToken},
	{"RevocationStopsStreams", false, checkRevocation},
	{"InviteWorksOnce", false, checkInvite},
	{"PathTricks", false, checkPaths},
	{"DoubledSlash", false, checkDoubledSlash},
	{"DeclaredHugeBody", true, checkDeclaredBodies},
	{"EndlessBodies", true, checkBodies},
	{"SlowHeaders", true, checkSlowHeaders},
	{"DeepJSON", false, checkDeepJSON},
	{"ManyIdleStreams", true, checkStreams},
	{"RangeAbuse", false, checkRanges},
	{"ManyTinyRanges", false, checkTinyRanges},
	{"MethodConfusion", false, checkMethods},
	{"ResponseHeaders", false, checkHeaders},
	{"ErrorsHideInternals", false, checkErrorLeaks},
	{"LogsHoldNoSecrets", false, checkLogs},
}

func newProbe(s Server) (*probe, error) {
	u, err := url.Parse(s.BaseURL)
	if err != nil || u.Host == "" || s.Logs == nil {
		return nil, fmt.Errorf("a server needs a base URL and a log reader")
	}
	p := &probe{Server: s, host: u.Host, secure: u.Scheme == "https", tag: "sec-" + strings.ToLower(api.NewKey()[:8]) + "/"}
	if u.Port() == "" {
		p.host = net.JoinHostPort(u.Hostname(), map[bool]string{false: "80", true: "443"}[p.secure])
	}
	return p, nil
}

// HTTP attacks a running server. The slowest checks are left out with -short.
func HTTP(t *testing.T, s Server) {
	p, err := newProbe(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range httpChecks {
		t.Run(c.name, func(t *testing.T) {
			if c.heavy && testing.Short() {
				t.Skip("slow: run without -short")
			}
			p.problems, p.absent, p.wait = nil, "", 0
			c.run(p)
			if p.absent != "" && len(p.problems) == 0 {
				t.Skip(p.absent)
			}
			verdict(t, c.name, slices.Compact(p.problems))
		})
	}
}
