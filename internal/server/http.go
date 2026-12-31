package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/sync/semaphore"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
	"github.com/bonito-labs/drive/web"
)

// Backend finds the account behind a token. Errors are *api.Error.
type Backend interface {
	Account(secret, session string) (api.Account, error)
}

const (
	maxSession = 200
	maxBody    = 1 << 20
	maxHashes  = 20 << 20
	maxCommit  = 32 << 20
)

type accountFunc func(http.ResponseWriter, *http.Request, api.Account) error

type driveFunc func(http.ResponseWriter, *http.Request, api.Drive) error

// sessions is a Backend that browsers can sign in to.
type sessions interface {
	SessionAccount(r *http.Request, cookie, session string) (api.Account, error)
}

// newHandler serves /v1 on top of a Backend, with any more routes added.
func newHandler(b Backend, more ...func(*http.ServeMux, func(string, accountFunc))) http.Handler {
	mux := http.NewServeMux()
	account := func(pattern string, h accountFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			a, err := authorize(b, r)
			if err == nil {
				// The console asks who it is when it opens, which renews the cookie there.
				if r.Pattern == "GET /v1/me" && bearer(r) == "" {
					http.SetCookie(w, cookie(r, sessionOf(r), sessionAge))
				}
				err = h(w, r, a)
			}
			if err != nil {
				writeError(w, r, err)
			}
		})
	}
	drive := func(pattern string, h driveFunc) {
		account(pattern, func(w http.ResponseWriter, r *http.Request, a api.Account) error {
			d, err := a.Open(r.Context(), r.PathValue("d"))
			if err != nil {
				return err
			}
			return h(w, r, d)
		})
	}

	account("GET /v1/me", getMe)
	account("PATCH /v1/me", patchMe)
	account("GET /v1/drives", getDrives)
	account("POST /v1/drives", postDrive)
	account("PATCH /v1/drives/{d}", patchDrive)
	account("DELETE /v1/drives/{d}", deleteDrive)
	account("GET /v1/drives/{d}/members", getMembers)
	account("PUT /v1/drives/{d}/members/{u}", putMember)
	account("DELETE /v1/drives/{d}/members/{u}", deleteMember)
	account("GET /v1/drives/{d}/invites", getInvites)
	account("POST /v1/drives/{d}/invites", postInvite)
	account("DELETE /v1/drives/{d}/invites/{i}", deleteInvite)
	account("GET /v1/tokens", getTokens)
	account("POST /v1/tokens", postToken)
	account("GET /v1/tokens/{t}/ends", getEnds)
	account("PATCH /v1/tokens/{t}", patchToken)
	account("DELETE /v1/tokens/{t}", deleteToken)
	account("GET /v1/users", getUsers)
	account("DELETE /v1/users/{u}", deleteUser)

	drive("GET /v1/drives/{d}", getDrive)
	drive("GET /v1/drives/{d}/entries", getEntries)
	drive("GET /v1/drives/{d}/stat", getStat)
	drive("GET /v1/drives/{d}/manifest", getManifest)
	drive("GET /v1/drives/{d}/blocks/{hash}", getBlock)
	drive("PUT /v1/drives/{d}/blocks/{hash}", putBlock)
	drive("POST /v1/drives/{d}/blocks/missing", postMissing)
	drive("POST /v1/drives/{d}/blocks/read", postRead)
	account("POST /v1/drives/{d}/commits", postCommit)
	drive("GET /v1/drives/{d}/commits/{seq}", getCommit)
	drive("POST /v1/drives/{d}/undo", postUndo)
	drive("GET /v1/drives/{d}/changes", getChanges)
	drive("GET /v1/drives/{d}/holds", getHolds)
	drive("GET /v1/drives/{d}/holds/{h}", getHeld)
	drive("POST /v1/drives/{d}/holds/{h}", postHold)
	drive("GET /v1/drives/{d}/rules", getRules)
	drive("PUT /v1/drives/{d}/rules", putRules)
	drive("GET /v1/drives/{d}/events", getEvents)
	drive("GET /v1/drives/{d}/history", getHistory)
	drive("GET /v1/drives/{d}/stale", getStale)
	drive("POST /v1/drives/{d}/grep", postGrep)
	drive("POST /v1/drives/{d}/search", postSearch)
	drive("GET /v1/drives/{d}/files/{path...}", getFile)
	drive("PUT /v1/drives/{d}/files/{path...}", putFile)
	drive("GET /v1/drives/{d}/thumbnails/{id}", newThumbnails().get)
	draftRoutes(account)

	for _, add := range more {
		add(mux, account)
	}

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		var allowed []string
		for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
			probe := r.Clone(r.Context())
			probe.Method = method
			if _, pattern := mux.Handler(probe); pattern != "/" && pattern != "" {
				allowed = append(allowed, method)
			}
		}
		if len(allowed) == 0 {
			writeError(w, r, api.Errorf(api.CodeNotFound, "This server has no such address. Check the URL."))
			return
		}
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		writeJSON(w, http.StatusMethodNotAllowed, errorBody{api.Errorf(api.CodeInvalid, "This address does not take %s. Use %s.", r.Method, strings.Join(allowed, " or "))})
	})

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Body != nil && r.Body != http.NoBody {
			body := &patient{ReadCloser: r.Body, rc: http.NewResponseController(w), start: time.Now()}
			body.wait()
			// In a copy, so that net/http still sees its own kind of body and
			// answers a refused upload without waiting for the rest of it.
			r = r.WithContext(r.Context())
			r.Body = body
		}
		if r.Header.Get(api.WaitHeader) != "" {
			waiting := newStillHere(w)
			defer waiting.answer(0)
			w = waiting
		}
		mux.ServeHTTP(w, r)
	})
}

// exact refuses the paths that a ServeMux would redirect to a cleaned one.
func exact(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if p := r.URL.EscapedPath(); p != "/" && path.Clean(p) != strings.TrimSuffix(p, "/") {
			writeError(w, r, api.Errorf(api.CodeBadName, "Paths need a name between slashes, and cannot contain . or .."))
			return
		}
		h.ServeHTTP(w, r)
	})
}

// A request body may bring nothing for bodyWait, and after that long it has to
// have come at bodyRate bytes a second.
const (
	bodyWait = 10 * time.Second
	bodyRate = 16 << 10
)

// patient gives up on a request body that has stopped arriving, or as good as.
type patient struct {
	io.ReadCloser
	rc    *http.ResponseController
	over  bool
	start time.Time
	got   int64
}

func (p *patient) wait() {
	until := time.Now().Add(bodyWait)
	if slow := p.start.Add(2*bodyWait + time.Duration(p.got)*time.Second/bodyRate); slow.Before(until) {
		until = slow
	}
	p.rc.SetReadDeadline(until) // tests may have no deadlines
}

func (p *patient) Read(b []byte) (int, error) {
	if !p.over {
		p.wait()
	}
	n, err := p.ReadCloser.Read(b)
	p.got += int64(n)
	if err == io.EOF && !p.over {
		p.over = true
		p.rc.SetReadDeadline(time.Time{})
	}
	return n, err
}

// bearer is the token a request sends, or "".
func bearer(r *http.Request) string {
	scheme, secret, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return secret
}

// authorize finds the account by the token, or by the browser's cookie when the
// backend takes one. The token wins.
func authorize(b Backend, r *http.Request) (api.Account, error) {
	if len(r.Header.Values("Authorization")) > 1 {
		return nil, api.Errorf(api.CodeInvalid, "This request has more than one Authorization header. Send one.")
	}
	secret, value := bearer(r), ""
	browsers, ok := b.(sessions)
	if ok && secret == "" {
		value = sessionOf(r)
	}
	if secret == "" && value == "" {
		return nil, api.Errorf(api.CodeUnauthorized, "This request has no token. Sign in, or send Authorization: Bearer with your token.")
	}
	if value != "" && r.Method != http.MethodGet && r.Method != http.MethodHead {
		if err := fromConsole(r); err != nil {
			return nil, err
		}
	}
	session := r.Header.Get("Bonito-Session")
	if len(session) > maxSession || strings.ContainsFunc(session, unicode.IsControl) {
		return nil, api.Errorf(api.CodeInvalid, "Bonito-Session can be at most %d bytes, without control characters.", maxSession)
	}
	if value != "" && r.Header.Get("Bonito-Console") == "1" {
		a, err := browsers.SessionAccount(r, value, session)
		if api.CodeOf(err) == api.CodeUnauthorized && err != nil {
			err = api.Errorf(api.CodeUnauthorized, "You are signed out. Sign in again.")
		}
		return a, err
	}
	if value != "" {
		return browsers.SessionAccount(r, value, session)
	}
	return b.Account(secret, session)
}

type errorBody struct {
	Error *api.Error `json:"error"`
}

func requestError(r *http.Request, err error) *api.Error {
	var refusal *api.Error
	if !errors.As(err, &refusal) {
		if r.Context().Err() == nil {
			slog.Error("request failed", "route", r.Pattern, "error", err)
		}
		refusal = api.Errorf(api.CodeInternal, "The server could not do that. Try again, or check the server log.")
	}
	return refusal
}

func writeError(w http.ResponseWriter, r *http.Request, err error) {
	refusal := requestError(r, err)
	writeJSON(w, refusal.Status(), errorBody{refusal})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	writeData(w, status, data, err)
}

func writeData(w http.ResponseWriter, status int, data []byte, err error) {
	if err != nil {
		slog.Error("encoding a reply", "error", err)
		status, data = http.StatusInternalServerError, []byte(`{"error":{"code":"internal","message":"The server could not do that. Check the server log."}}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(data)
}

func reply(w http.ResponseWriter, v any, err error) error {
	if err == nil {
		writeJSON(w, http.StatusOK, v)
	}
	return err
}

// packFrom is the size from which compressing saves more than it costs.
const packFrom = 2 << 10

var packers = sync.Pool{New: func() any {
	z, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
	return z
}}

// replyPacked is reply for long lists, compressed if the caller takes that. The
// size of a compressed reply hints at what is in it, and others choose some of the
// names and messages there. So never use it for a reply with a token, a code, a
// link or any other secret.
func replyPacked(w http.ResponseWriter, r *http.Request, v any, err error) error {
	if err != nil {
		return err
	}
	w.Header().Set("Vary", "Accept-Encoding")
	data, err := json.Marshal(v)
	if err != nil || len(data) < packFrom || !web.AcceptsGzip(r.Header.Get("Accept-Encoding")) {
		writeData(w, http.StatusOK, data, err)
		return nil
	}
	var packed bytes.Buffer
	z := packers.Get().(*gzip.Writer)
	z.Reset(&packed)
	z.Write(data)
	z.Close()
	packers.Put(z)
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Set("Content-Length", strconv.Itoa(packed.Len()))
	writeData(w, http.StatusOK, packed.Bytes(), nil)
	return nil
}

func replyList[T any](w http.ResponseWriter, name string, items []T, err error) error {
	if items == nil {
		items = []T{}
	}
	return reply(w, map[string][]T{name: items}, err)
}

func done(w http.ResponseWriter, err error) error {
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

func readError(err error, what string) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return api.Errorf(api.CodeTooLarge, "That is more than %d bytes, the limit here. Send less at once.", tooLarge.Limit)
	}
	return api.Errorf(api.CodeInvalid, "%s", what)
}

func decode(w http.ResponseWriter, r *http.Request, limit int64, v any) error {
	// A page on another site can make a browser send text, but not JSON.
	if kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || kind != "application/json" {
		return api.Errorf(api.CodeInvalid, "Send the body with Content-Type: application/json.")
	}
	if r.ContentLength > limit {
		return readError(&http.MaxBytesError{Limit: limit}, "")
	}
	dec := json.NewDecoder(&oneSpace{r: http.MaxBytesReader(w, r.Body, limit)})
	read := func() error { return dec.Decode(v) }
	if c, ok := v.(*commitBody); ok {
		read = func() error { return c.read(dec) }
	}
	if err := read(); err != nil {
		return readError(err, "The request body is not the JSON expected here: "+err.Error())
	}
	if _, err := dec.Token(); err != io.EOF {
		return readError(err, "The request body has more after the JSON. Send one JSON value.")
	}
	return nil
}

// oneSpace makes one of each run of spaces between the values of JSON. After
// every read json.Decoder looks at all spaces before the next value again, so
// 32 MB of them would keep a core busy for many seconds.
type oneSpace struct {
	r                       io.Reader
	inString, escape, space bool
}

func (o *oneSpace) Read(p []byte) (int, error) {
	for {
		n, err := o.r.Read(p)
		kept := p[:0]
		for _, b := range p[:n] {
			space := !o.inString && (b == ' ' || b == '\n' || b == '\t' || b == '\r')
			if space && o.space {
				continue
			}
			o.space = space
			switch {
			case o.escape:
				o.escape = false
			case b == '"':
				o.inString = !o.inString
			case b == '\\':
				o.escape = o.inString
			}
			kept = append(kept, b)
		}
		if len(kept) > 0 || err != nil || len(p) == 0 {
			return len(kept), err
		}
	}
}

// query reads query values and keeps the first one that does not parse.
type query struct {
	url.Values
	err error
}

func (q *query) number(name string, fallback int64) int64 {
	if !q.Has(name) {
		return fallback
	}
	n, err := strconv.ParseInt(q.Get(name), 10, 64)
	if err != nil && q.err == nil {
		q.err = api.Errorf(api.CodeInvalid, "%s must be a whole number.", name)
	}
	return n
}

func (q *query) flag(name string) bool {
	if !q.Has(name) {
		return false
	}
	v, err := strconv.ParseBool(q.Get(name))
	if err != nil && q.err == nil {
		q.err = api.Errorf(api.CodeInvalid, "%s must be true or false.", name)
	}
	return v
}

func readQuery(r *http.Request) *query { return &query{Values: r.URL.Query()} }

func getMe(w http.ResponseWriter, r *http.Request, a api.Account) error {
	me, err := a.Me(r.Context())
	return reply(w, me, err)
}

func patchMe(w http.ResponseWriter, r *http.Request, a api.Account) error {
	profile, ok := a.(api.Profile)
	if !ok {
		return api.Errorf(api.CodeInvalid, "This server does not support changing your name.")
	}
	var change api.NameChange
	if err := decode(w, r, maxBody, &change); err != nil {
		return err
	}
	user, err := profile.RenameMe(r.Context(), change)
	return reply(w, user, err)
}

func getDrives(w http.ResponseWriter, r *http.Request, a api.Account) error {
	drives, err := a.Drives(r.Context())
	return replyList(w, "drives", drives, err)
}

type nameBody struct {
	Name string `json:"name"`
}

func postDrive(w http.ResponseWriter, r *http.Request, a api.Account) error {
	var body nameBody
	if err := decode(w, r, maxBody, &body); err != nil {
		return err
	}
	info, err := a.CreateDrive(r.Context(), body.Name)
	return reply(w, info, err)
}

func patchDrive(w http.ResponseWriter, r *http.Request, a api.Account) error {
	var body nameBody
	if err := decode(w, r, maxBody, &body); err != nil {
		return err
	}
	return done(w, a.RenameDrive(r.Context(), r.PathValue("d"), body.Name))
}

func deleteDrive(w http.ResponseWriter, r *http.Request, a api.Account) error {
	return done(w, a.DeleteDrive(r.Context(), r.PathValue("d")))
}

func getMembers(w http.ResponseWriter, r *http.Request, a api.Account) error {
	members, err := a.Members(r.Context(), r.PathValue("d"))
	return replyList(w, "members", members, err)
}

func putMember(w http.ResponseWriter, r *http.Request, a api.Account) error {
	var body struct {
		Role api.Role `json:"role"`
	}
	if err := decode(w, r, maxBody, &body); err != nil {
		return err
	}
	return done(w, a.SetMember(r.Context(), r.PathValue("d"), r.PathValue("u"), body.Role))
}

func deleteMember(w http.ResponseWriter, r *http.Request, a api.Account) error {
	return done(w, a.RemoveMember(r.Context(), r.PathValue("d"), r.PathValue("u")))
}

func getInvites(w http.ResponseWriter, r *http.Request, a api.Account) error {
	invites, err := a.Invites(r.Context(), r.PathValue("d"))
	return replyList(w, "invites", invites, err)
}

func postInvite(w http.ResponseWriter, r *http.Request, a api.Account) error {
	var body struct {
		Role api.Role      `json:"role"`
		TTL  time.Duration `json:"ttl"`
	}
	if err := decode(w, r, maxBody, &body); err != nil {
		return err
	}
	invite, err := a.CreateInvite(r.Context(), r.PathValue("d"), body.Role, body.TTL)
	return reply(w, invite, err)
}

func deleteInvite(w http.ResponseWriter, r *http.Request, a api.Account) error {
	return done(w, a.RevokeInvite(r.Context(), r.PathValue("d"), r.PathValue("i")))
}

func getTokens(w http.ResponseWriter, r *http.Request, a api.Account) error {
	tokens, err := a.Tokens(r.Context())
	return replyList(w, "tokens", tokens, err)
}

func postToken(w http.ResponseWriter, r *http.Request, a api.Account) error {
	var body api.TokenRequest
	if err := decode(w, r, maxBody, &body); err != nil {
		return err
	}
	token, err := a.CreateToken(r.Context(), body)
	return reply(w, token, err)
}

func patchToken(w http.ResponseWriter, r *http.Request, a api.Account) error {
	var body struct {
		TTL *time.Duration `json:"ttl"`
	}
	if err := decode(w, r, maxBody, &body); err != nil {
		return err
	}
	if body.TTL == nil { // none would mean that the token never ends
		return api.Errorf(api.CodeInvalid, "Say when the token ends with ttl, or 0 for never.")
	}
	token, err := a.ExtendToken(r.Context(), r.PathValue("t"), *body.TTL)
	return reply(w, token, err)
}

func deleteToken(w http.ResponseWriter, r *http.Request, a api.Account) error {
	ended, err := a.RevokeToken(r.Context(), r.PathValue("t"))
	return reply(w, ended, err)
}

// getEnds says what deleteToken would end.
func getEnds(w http.ResponseWriter, r *http.Request, a api.Account) error {
	e, ok := a.(api.Endings)
	if !ok {
		return api.Errorf(api.CodeInvalid, "This server cannot say what ends with a token.")
	}
	ends, err := e.EndsWith(r.Context(), r.PathValue("t"))
	return reply(w, ends, err)
}

func getUsers(w http.ResponseWriter, r *http.Request, a api.Account) error {
	users, err := a.Users(r.Context())
	return replyList(w, "users", users, err)
}

func deleteUser(w http.ResponseWriter, r *http.Request, a api.Account) error {
	return done(w, a.RemoveUser(r.Context(), r.PathValue("u")))
}

func getDrive(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	info, err := d.Info(r.Context())
	return reply(w, info, err)
}

func getEntries(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	q := readQuery(r)
	opt := api.ListOptions{
		Folder: q.Get("folder"), Recursive: q.flag("recursive"), Glob: q.Get("glob"), Deleted: q.flag("deleted"), Gone: q.Get("gone"),
		AsOf: q.number("as_of", 0), Cursor: q.Get("cursor"), Limit: int(q.number("limit", 0)),
	}
	if q.err != nil {
		return q.err
	}
	page, err := d.List(r.Context(), opt)
	return replyPacked(w, r, page, err)
}

func getStat(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	q := r.URL.Query()
	var e api.Entry
	var err error
	if q.Has("id") {
		e, err = d.StatID(r.Context(), q.Get("id"))
	} else {
		e, err = d.Stat(r.Context(), q.Get("path"))
	}
	return reply(w, e, err)
}

func getManifest(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	q := readQuery(r)
	rev := q.number("rev", 0)
	if q.err != nil {
		return q.err
	}
	m, err := d.Manifest(r.Context(), q.Get("id"), rev)
	return reply(w, m, err)
}

func postMissing(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	var body struct {
		Hashes []string `json:"hashes"`
	}
	if err := decode(w, r, maxHashes, &body); err != nil {
		return err
	}
	missing, err := d.MissingBlocks(r.Context(), body.Hashes)
	return replyList(w, "missing", missing, err)
}

// commitBody is a commit as it is sent. It is read op by op, and stops at the most
// operations a commit may have, however many a body names.
type commitBody struct{ api.CommitRequest }

func (c *commitBody) read(dec *json.Decoder) error {
	if start, err := dec.Token(); err != nil {
		return err
	} else if start != json.Delim('{') {
		return errors.New("a commit is an object")
	}
	rest := map[string]json.RawMessage{}
	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			return err
		}
		if name := name.(string); !strings.EqualFold(name, "ops") { // encoding/json takes any case
			var value json.RawMessage
			if err := dec.Decode(&value); err != nil {
				return err
			}
			rest[name] = value
			continue
		}
		c.Ops = nil
		if start, err := dec.Token(); err != nil {
			return err
		} else if start == nil {
			continue
		} else if start != json.Delim('[') {
			return errors.New("ops must be a list")
		}
		for dec.More() {
			if len(c.Ops) == api.MaxOps {
				return fmt.Errorf("a commit has at most %d operations", api.MaxOps)
			}
			var op api.Op
			if err := dec.Decode(&op); err != nil {
				return err
			}
			c.Ops = append(c.Ops, op)
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	others, err := json.Marshal(rest)
	if err != nil {
		return err
	}
	return json.Unmarshal(others, &c.CommitRequest)
}

// Commit bodies of more than smallCommit are read a few at a time, and only some
// of those places are for one person, with all their computers and agents. A
// place cannot be taken back from a slow upload, so nobody gets them all.
const (
	smallCommit    = 256 << 10
	largeCommits   = 6
	largePerPerson = 3
)

// turns makes requests wait for a place, first those of one person among
// themselves, so that one person never holds up the others.
type turns struct {
	places *semaphore.Weighted
	mu     sync.Mutex
	of     map[string]*queue
}

type queue struct {
	places *semaphore.Weighted
	users  int
}

var largeTurns = turns{places: semaphore.NewWeighted(largeCommits), of: map[string]*queue{}}

func (t *turns) wait(ctx context.Context, who string) (leave func(), err error) {
	t.mu.Lock()
	own := t.of[who]
	if own == nil {
		own = &queue{places: semaphore.NewWeighted(largePerPerson)}
		t.of[who] = own
	}
	own.users++
	t.mu.Unlock()
	forget := func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if own.users--; own.users == 0 {
			delete(t.of, who)
		}
	}
	if err := own.places.Acquire(ctx, 1); err != nil {
		forget()
		return nil, err
	}
	if err := t.places.Acquire(ctx, 1); err != nil {
		own.places.Release(1)
		forget()
		return nil, err
	}
	return func() {
		t.places.Release(1)
		own.places.Release(1)
		forget()
	}, nil
}

func postCommit(w http.ResponseWriter, r *http.Request, a api.Account) error {
	d, err := a.Open(r.Context(), r.PathValue("d"))
	if err != nil {
		return err
	}
	info, err := d.Info(r.Context())
	if err != nil {
		return err
	}
	if !info.Write {
		return api.Errorf(api.CodeForbidden, "This access is read only.")
	}
	if r.ContentLength < 0 || r.ContentLength > smallCommit {
		me, err := a.Me(r.Context())
		if err != nil {
			return err
		}
		leave, err := largeTurns.wait(r.Context(), me.User.ID)
		if err != nil {
			return err
		}
		defer leave()
		// Waiting for a place is not slow sending.
		if body, ok := r.Body.(*patient); ok {
			body.start = time.Now()
		}
	}
	var body commitBody
	if err := decode(w, r, maxCommit, &body); err != nil {
		return err
	}
	result, err := d.Commit(r.Context(), body.CommitRequest)
	return reply(w, result, err)
}

func postUndo(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	var body struct {
		history.Selection
		DryRun  bool    `json:"dry_run"`
		Message string  `json:"message"`
		Review  *string `json:"review"`
	}
	if err := decode(w, r, maxBody, &body); err != nil {
		return err
	}
	opt := history.Options{DryRun: body.DryRun, Review: body.Review, Message: body.Message, Session: r.Header.Get("Bonito-Session"), Once: body.Review == nil}
	if bearer(r) == "" {
		opt.Deletes = api.GuardMeant // the console asks first
	}
	done, err := history.Undo(r.Context(), d, body.Selection, opt)
	if err != nil && body.DryRun && r.Context().Err() != nil {
		return api.Errorf(api.CodeUnavailable, "The server is stopping. Try again in a moment.")
	}
	if err != nil && len(done.Commits) != 0 {
		// A later batch failed. Report confirmed progress without repeating paths.
		refusal := *requestError(r, err)
		items := "requested changes"
		if body.Review != nil {
			items = "reviewed items"
		}
		refusal.Message = fmt.Sprintf("Undo stopped after completing %d of the %s. %s", len(done.Done), items, refusal.Message)
		writeJSON(w, refusal.Status(), struct {
			Error     api.Error `json:"error"`
			Completed int       `json:"completed"`
			Commits   []int64   `json:"commits"`
		}{refusal, len(done.Done), done.Commits})
		return nil
	}
	return reply(w, struct {
		history.Result
		Version int `json:"plan_version,omitempty"`
	}{done, history.PlanVersion}, err)
}

func getCommit(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	seq, err := strconv.ParseInt(r.PathValue("seq"), 10, 64)
	if err != nil {
		return api.Errorf(api.CodeInvalid, "A commit number must be a whole number.")
	}
	c, err := d.CommitAt(r.Context(), seq)
	return reply(w, c, err)
}

func getChanges(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	q := readQuery(r)
	after, limit := q.number("after", 0), q.number("limit", 0)
	if q.err != nil {
		return q.err
	}
	page, err := d.Changes(r.Context(), after, int(limit))
	return replyPacked(w, r, page, err)
}

func getHolds(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	holds, err := d.Holds(r.Context())
	return replyList(w, "holds", holds, err)
}

func getHeld(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	detail, err := d.Held(r.Context(), r.PathValue("h"))
	return reply(w, detail, err)
}

func getRules(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	list, err := d.Rules(r.Context())
	return reply(w, list, err)
}

func putRules(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	var list api.Rules
	if err := decode(w, r, maxBody, &list); err != nil {
		return err
	}
	list, err := d.SetRules(r.Context(), list)
	return reply(w, list, err)
}

func postHold(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	var body struct {
		Approve *bool  `json:"approve"`
		Mark    string `json:"mark"`
	}
	if err := decode(w, r, maxBody, &body); err != nil {
		return err
	}
	if body.Approve == nil {
		return api.Errorf(api.CodeInvalid, "Say approve: true to let it go ahead, or approve: false to refuse it.")
	}
	result, err := d.SettleHold(r.Context(), r.PathValue("h"), *body.Approve, body.Mark)
	return reply(w, result, err)
}

func getHistory(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	q := readQuery(r)
	opt := api.HistoryOptions{
		Path: q.Get("path"), ID: q.Get("id"), User: q.Get("user"), Session: q.Get("session"),
		Before: q.number("before", 0), Limit: int(q.number("limit", 0)),
		ForUndo: q.flag("for_undo"), ForStale: q.flag("for_stale"), ForWriters: q.flag("for_writers"),
	}
	if q.err != nil {
		return q.err
	}
	if q.Has("until") {
		until, err := time.Parse(time.RFC3339Nano, q.Get("until"))
		if err != nil {
			return api.Errorf(api.CodeInvalid, "until must be a time such as 2026-03-01T12:00:00Z.")
		}
		opt.Until = &until
	}
	if q.Has("since") && opt.ForWriters {
		since, err := time.Parse(time.RFC3339Nano, q.Get("since"))
		if err != nil {
			return api.Errorf(api.CodeInvalid, "since must be a time such as 2026-03-01T12:00:00Z.")
		}
		opt.Since = &since
	}
	page, err := d.History(r.Context(), opt)
	return replyPacked(w, r, page, err)
}

// staleRoom bounds the memory of one scan. The client does a larger one itself.
const staleRoom = 500000

func getStale(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	q := readQuery(r)
	opt := history.StaleOptions{
		Folder: q.Get("folder"), Limit: int(q.number("limit", 0)),
		All: q.flag("all"), RequireCoverage: q.flag("coverage"), Room: staleRoom,
	}
	if q.err != nil {
		return q.err
	}
	report, err := history.StaleWith(r.Context(), d, opt)
	if err != nil && r.Context().Err() != nil {
		return api.Errorf(api.CodeUnavailable, "The server is stopping. Try again in a moment.")
	}
	return reply(w, report.Reply(), err)
}

func postGrep(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	var opt api.GrepOptions
	if err := decode(w, r, maxBody, &opt); err != nil {
		return err
	}
	page, err := d.Grep(r.Context(), opt)
	return reply(w, page, err)
}

func postSearch(w http.ResponseWriter, r *http.Request, d api.Drive) error {
	var opt api.SearchOptions
	if err := decode(w, r, maxBody, &opt); err != nil {
		return err
	}
	page, err := d.Search(r.Context(), opt)
	return reply(w, page, err)
}
