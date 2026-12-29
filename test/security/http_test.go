package security

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func body(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

type logBook struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBook) add(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b.WriteString(line + "\n")
}

func (l *logBook) read() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func serve(t *testing.T, h http.Handler, headerTimeout time.Duration, logs *logBook, token string) Server {
	s := httptest.NewUnstartedServer(h)
	s.Config.ReadHeaderTimeout = headerTimeout
	s.Start()
	t.Cleanup(s.Close)
	t.Cleanup(s.CloseClientConnections)
	return Server{BaseURL: s.URL, OwnerToken: token, Drive: "drv_1", Logs: logs.read}
}

// sloppy makes every mistake the suite looks for.
func sloppy(t *testing.T) Server {
	logs := &logBook{}
	var lock sync.Mutex
	const token = "bon_sloppyowner"
	return serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logs.add(r.Method + " " + r.RequestURI + " " + r.Header.Get("Authorization") + " " + r.Header.Get("Cookie"))
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		switch {
		case strings.HasSuffix(r.URL.Path, "/events"):
			if r.URL.Query().Get("after") != "0" {
				lock.Lock()
				defer lock.Unlock()
				<-r.Context().Done()
				return
			}
			for r.Context().Err() == nil {
				io.WriteString(w, "data: {\"seq\":1}\n\n")
				w.(http.Flusher).Flush()
				time.Sleep(10 * time.Millisecond)
			}
			return
		case r.URL.Path == "/v1/me" && r.Header.Get("Authorization") == "Bearer "+token:
			lock.Lock()
			lock.Unlock()
		}
		if r.Method == http.MethodTrace {
			r.Header.Write(w)
			return
		}
		io.Copy(io.Discard, r.Body)
		switch {
		case r.Header.Get("Range") != "":
			w.WriteHeader(http.StatusInternalServerError)
			return
		case r.URL.Path == "/v1/session":
			h.Set("Set-Cookie", "bonito_session=sloppycookie")
		case r.URL.Path == "/v1/tokens":
			w.Write(body(api.NewToken{Info: api.TokenInfo{ID: "tok_1"}, Secret: "bon_sloppyscoped"}))
			return
		case strings.HasSuffix(r.URL.Path, "/invites"):
			w.Write(body(api.Invite{URL: "http://x/join#sloppycode"}))
			return
		}
		h.Set("Content-Type", "text/html")
		if strings.Contains(r.RequestURI, "passwd") {
			io.WriteString(w, "root:x:0:0:")
		}
		fmt.Fprintf(w, "open /Users/someone/data: goroutine 1 main.go:12 %s", r.URL.RawQuery)
	}), 0, logs, token)
}

// careful is just enough of a server to get every check right.
type careful struct {
	mu      sync.Mutex
	logs    logBook
	files   map[string]string
	tokens  map[string]*key // by secret
	cookies map[string]bool
	invites map[string]bool
	changed chan struct{}
	seq     int
}

type key struct {
	id, folder string
	scoped     bool
	write      bool
	gone       chan struct{}
}

func newCareful(t *testing.T) Server {
	const token = "bon_carefulowner"
	c := &careful{
		files: map[string]string{}, cookies: map[string]bool{}, invites: map[string]bool{}, changed: make(chan struct{}),
		tokens: map[string]*key{token: {write: true, gone: make(chan struct{})}},
	}
	return serve(t, c, 200*time.Millisecond, &c.logs, token)
}

func refuse(w http.ResponseWriter, code api.Code, message string) {
	err := api.Errorf(code, "%s", message)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(err.Status())
	w.Write(body(map[string]any{"error": err}))
}

func (c *careful) caller(r *http.Request) (k *key, cookie bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	auth := r.Header.Values("Authorization")
	if len(auth) == 1 {
		secret, ok := strings.CutPrefix(auth[0], "Bearer ")
		if ok {
			return c.tokens[secret], false
		}
	}
	if len(auth) == 0 {
		if got, err := r.Cookie("bonito_session"); err == nil && c.cookies[got.Value] {
			return &key{write: true, gone: make(chan struct{})}, true
		}
	}
	return nil, false
}

func (c *careful) commit() {
	c.seq++
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *careful) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.logs.add(r.Method + " " + r.URL.EscapedPath())
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	p, own := r.URL.Path, "http://"+r.Host
	origin := r.Header.Get("Origin")
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case !strings.HasPrefix(r.Host, "127.0.0.1:") || r.URL.IsAbs() && r.URL.Host != r.Host:
		refuse(w, api.CodeForbidden, "Unknown host.")
		return
	case !read && origin != "" && origin != own:
		refuse(w, api.CodeForbidden, "Another site may not do that.")
		return
	case strings.Contains(p, "..") || strings.ContainsAny(p, "\x00\n\\") || strings.Contains(p, "//") || strings.HasSuffix(p, "/."):
		refuse(w, api.CodeBadName, "That path cannot be used.")
		return
	}
	if p == "/" {
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		io.WriteString(w, "<!doctype html>")
		return
	}
	limit := int64(1 << 20)
	if strings.Contains(p, "/blocks/") {
		limit = api.BlockSize
	}
	if r.ContentLength > limit {
		refuse(w, api.CodeTooLarge, "Too large.")
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		refuse(w, api.CodeTooLarge, "Too large.")
		return
	}
	isJSON := r.Header.Get("Content-Type") == "application/json" && !strings.Contains(p, "/files/") && !strings.Contains(p, "/blocks/")
	var in struct {
		api.CommitRequest
		Token, Code, Label string
		Grants             []api.Grant
	}
	if isJSON && json.Unmarshal(data, &in) != nil {
		refuse(w, api.CodeInvalid, "That is not valid JSON.")
		return
	}

	if r.Method == http.MethodPost && (p == "/v1/session" || p == "/v1/join") {
		c.mu.Lock()
		defer c.mu.Unlock()
		switch {
		case !isJSON:
			refuse(w, api.CodeInvalid, "Send JSON.")
		case p == "/v1/join" && c.invites[in.Code]:
			delete(c.invites, in.Code)
			w.Write(body(map[string]any{"token": api.NewToken{}}))
		case p == "/v1/session" && c.tokens[in.Token] != nil:
			value := api.NewKey()
			c.cookies[value] = true
			http.SetCookie(w, &http.Cookie{Name: "bonito_session", Value: value, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			w.WriteHeader(http.StatusNoContent)
		default:
			refuse(w, api.CodeNotFound, "That code does not work.")
		}
		return
	}

	k, cookie := c.caller(r)
	switch {
	case k == nil:
		refuse(w, api.CodeUnauthorized, "Sign in first.")
		return
	case cookie && !read && (origin != own || r.Header.Get("Bonito-Console") != "1"):
		refuse(w, api.CodeForbidden, "Only the console may do that.")
		return
	}
	rest, inDrive := strings.CutPrefix(p, "/v1/drives/drv_1")
	name, isFile := strings.CutPrefix(rest, "/files/")
	switch {
	case p == "/v1/me" && r.Method == http.MethodGet:
		w.Write(body(api.Me{}))
	case p == "/v1/tokens" && r.Method == http.MethodPost:
		switch {
		case k.scoped:
			refuse(w, api.CodeForbidden, "Not with this token.")
		case !isJSON:
			refuse(w, api.CodeInvalid, "Send JSON.")
		default:
			made := &key{id: "tok_" + api.NewKey(), write: true, gone: make(chan struct{})}
			if len(in.Grants) > 0 {
				made.scoped, made.folder, made.write = true, in.Grants[0].Folder, in.Grants[0].Write
			}
			secret := "bon_" + api.NewKey()
			c.mu.Lock()
			c.tokens[secret] = made
			c.mu.Unlock()
			w.Write(body(api.NewToken{Info: api.TokenInfo{ID: made.id}, Secret: secret}))
		}
	case strings.HasPrefix(p, "/v1/tokens/") && r.Method == http.MethodDelete && !k.scoped:
		c.mu.Lock()
		for secret, t := range c.tokens {
			if "/v1/tokens/"+t.id == p {
				delete(c.tokens, secret)
				close(t.gone)
			}
		}
		c.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case !inDrive:
		refuse(w, api.CodeNotFound, "There is nothing there.")
	case rest == "/invites" && r.Method == http.MethodPost && !k.scoped:
		code := api.NewKey()
		c.mu.Lock()
		c.invites[code] = true
		c.mu.Unlock()
		w.Write(body(api.Invite{URL: own + "/join#" + code}))
	case rest == "/commits" && r.Method == http.MethodPost:
		switch {
		case !k.write || k.scoped:
			refuse(w, api.CodeForbidden, "This access is read only.")
		case !isJSON || len(in.Ops) == 0 || len(in.Ops) > api.MaxOps:
			refuse(w, api.CodeInvalid, "That is not a commit.")
		default:
			c.mu.Lock()
			for _, op := range in.Ops {
				if op.Content != nil {
					c.files[op.Path] = string(op.Content.Inline)
				}
			}
			c.commit()
			c.mu.Unlock()
			w.Write(body(api.CommitResult{}))
		}
	case isFile && read:
		c.mu.Lock()
		data, ok := c.files[name]
		c.mu.Unlock()
		if !ok || k.scoped && !strings.HasPrefix(name, k.folder+"/") {
			refuse(w, api.CodeNotFound, "There is nothing there.")
			return
		}
		h.Set("Content-Type", "text/plain; charset=utf-8")
		if strings.HasSuffix(strings.ToLower(name), "html") || strings.HasSuffix(name, ".HTM") || strings.HasSuffix(name, ".svg") {
			h.Set("Content-Type", "text/html; charset=utf-8")
		}
		h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
		if strings.Count(r.Header.Get("Range"), ",") > 16 {
			r.Header.Del("Range")
		}
		if r.URL.Query().Get("download") == "1" {
			h.Set("Content-Disposition", "attachment")
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(data))
	case rest == "/events" && read:
		h.Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		for {
			c.mu.Lock()
			changed := c.changed
			c.mu.Unlock()
			select {
			case <-k.gone:
				return
			case <-r.Context().Done():
				return
			case <-changed:
				io.WriteString(w, "data: {\"seq\":1}\n\n")
				w.(http.Flusher).Flush()
			}
		}
	case k.scoped:
		refuse(w, api.CodeForbidden, "Not with this token.")
	default:
		refuse(w, api.CodeNotFound, "There is nothing there.")
	}
}

func quick(t *testing.T) {
	slow, endless, streams, revoke, answer := slowWait, endlessBody, idleStreams, revokeWait, replyWait
	slowWait, endlessBody, idleStreams, revokeWait, replyWait = 600*time.Millisecond, 4<<20, 1100, 200*time.Millisecond, 500*time.Millisecond
	if testing.Short() {
		idleStreams = 100
	}
	t.Cleanup(func() {
		slowWait, endlessBody, idleStreams, revokeWait, replyWait = slow, endless, streams, revoke, answer
	})
}

func TestHTTPChecksPass(t *testing.T) {
	quick(t)
	HTTP(t, newCareful(t))
}

func TestHTTPChecksCanFail(t *testing.T) {
	quick(t)
	s := sloppy(t)
	for _, c := range httpChecks {
		t.Run(c.name, func(t *testing.T) {
			if c.heavy && testing.Short() {
				t.Skip("slow: run without -short")
			}
			p, err := newProbe(s)
			if err != nil {
				t.Fatal(err)
			}
			c.run(p)
			if len(p.problems) == 0 {
				t.Error("a sloppy server passed")
			}
		})
	}
}
