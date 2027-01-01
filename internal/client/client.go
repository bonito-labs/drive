// Package client is api.Account and api.Drive over HTTP, and the block transfer
// that works with any drive.
package client

import (
	"context"
	"crypto/tls"
	"encoding/base32"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/bonito-labs/drive/internal/api"
)

// Config says which server to use and as whom.
type Config struct {
	URL, Token, Session string
	HTTP                *http.Client
	Patience            time.Duration // how long to retry when the server is unreachable; 0 means 10 s, negative means no retry except for the rest of a block or after silence in a download
	Fingerprint         string        // the only key the server may have, instead of one an authority vouches for
	// Moved is called once the server that the old one moved to has answered,
	// so that its address can be saved.
	Moved func(url, fingerprint string)
}

var base32Plain = base32.StdEncoding.WithPadding(base32.NoPadding)

const (
	defaultPatience = 10 * time.Second
	firstPause      = 50 * time.Millisecond
	longestPause    = 2 * time.Second
	maxReply        = 256 << 20
	maxRefusal      = 4 << 20
)

type conn struct {
	token, session string
	patience       time.Duration
	broken         error // why no request can be made
	movement
}

// New returns the account a token stands for. It does not connect yet.
func New(cfg Config) api.Account { return dial(cfg) }

func dial(cfg Config) *conn {
	c := &conn{token: cfg.Token, session: cfg.Session, patience: cfg.Patience}
	c.custom, c.save = cfg.HTTP, cfg.Moved
	if c.patience == 0 {
		c.patience = defaultPatience
	}
	at := &target{}
	u, err := url.Parse(strings.TrimRight(cfg.URL, "/"))
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		c.broken = api.Errorf(api.CodeInvalid, "The server address must look like https://host or http://host:port.")
	case strings.ContainsFunc(cfg.Token+cfg.Session, unicode.IsControl):
		c.broken = api.Errorf(api.CodeInvalid, "The token or session has a line break or control character. Copy it again.")
	default:
		u.User, u.RawQuery, u.Fragment = nil, "", ""
		at.base, at.host = u.String(), u.Host
		at.secure = u.Scheme == "https" || onThisComputer(u.Hostname())
	}
	if cfg.Fingerprint != "" && u != nil && u.Scheme == "http" && !onThisComputer(u.Hostname()) {
		c.broken = api.Errorf(api.CodeInvalid, "This server has its own certificate, so its address must start with https://.")
	}
	at.fingerprint = cfg.Fingerprint
	client, err := httpClient(cfg.HTTP, cfg.Fingerprint)
	if err != nil && c.broken == nil {
		c.broken = err
	}
	at.http.Store(client)
	c.to.Store(at)
	return c
}

func httpClient(custom *http.Client, fingerprint string) (*http.Client, error) {
	var c http.Client
	var broken error
	if custom != nil {
		c = *custom
	} else {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.DialContext = dialWire
		t.MaxIdleConnsPerHost = 32
		c.Transport = t
	}
	if fingerprint != "" {
		if c.Transport == nil {
			c.Transport = http.DefaultTransport
		}
		if t, ok := c.Transport.(*http.Transport); ok {
			t = t.Clone()
			t.TLSClientConfig, t.DialTLSContext, t.DialTLS = pin(fingerprint), nil, nil
			c.Transport = t
		} else {
			broken = api.Errorf(api.CodeInvalid, "A fingerprint cannot be checked over this HTTP client.")
		}
	}
	// Bonito never redirects, and following one could hand the token to someone else.
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c, broken
}

type request struct {
	method, path string // path is already escaped
	query        url.Values
	body         []byte
	contentType  string
	repeatable   bool      // safe to send again after it may have arrived
	dry          bool      // changes nothing, whatever its method
	download     bool      // stalledFor holds for the reply
	until        time.Time // keep asking at least until then, whatever the patience
}

func get(path string, query url.Values) request {
	return request{method: http.MethodGet, path: path, query: query, repeatable: true}
}

func send(method, path string, body any) (request, error) {
	req := request{method: method, path: path}
	if body == nil {
		return req, nil
	}
	data, err := json.Marshal(body)
	req.body, req.contentType = data, "application/json"
	return req, err
}

// seg escapes one path segment, including the two the server would clean away.
func seg(s string) string {
	switch s {
	case ".":
		return "%2E"
	case "..":
		return "%2E%2E"
	}
	return url.PathEscape(s)
}

// lentBody lets the caller have its buffer back: the transport may still be
// reading a request body after the reply has arrived.
type lentBody struct {
	mu   sync.Mutex
	data []byte
}

func (b *lentBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, b.data)
	b.data = b.data[n:]
	return n, nil
}

func (b *lentBody) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.data = nil
	return nil
}

func (c *conn) attempt(ctx context.Context, at *target, req request, stalled bool) (*http.Response, func(), error) {
	target := at.base + req.path
	if len(req.query) > 0 {
		target += "?" + req.query.Encode()
	}
	r, err := http.NewRequestWithContext(ctx, req.method, target, nil)
	if err != nil {
		return nil, nil, err
	}
	release := func() {}
	if len(req.body) > 0 {
		body := &lentBody{data: req.body}
		r.Body, r.ContentLength = body, int64(len(req.body))
		r.Header.Set("Content-Type", req.contentType)
		release = func() { body.Close() }
	}
	if r.Method != http.MethodGet {
		r.Header.Set(api.WaitHeader, "1")
	}
	if c.token != "" {
		r.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.session != "" {
		r.Header.Set("Bonito-Session", c.session)
	}
	client := at.http.Load()
	s := &listening{limit: silentFor}
	if req.download {
		s.whole, s.renew = true, func() { at.renew(client) }
		if !stalled {
			s.limit = stalledFor
		}
	}
	resp, err := patiently(client, r, s)
	return resp, release, err
}

// dropped is a reply that broke off while it was read.
type dropped struct{ err error }

func (d dropped) Error() string { return d.err.Error() }

// call sends a request, retrying within patience, and gives a successful reply
// to read. A reply that read keeps is its to close.
func (c *conn) call(ctx context.Context, req request, read func(*http.Response) (keep bool, err error)) error {
	if c.broken != nil {
		return c.broken
	}
	deadline := time.Now().Add(c.patience)
	// Once an attempt may have arrived, a later one that fails to connect cannot say nothing was saved.
	arrived := false
	writes := !req.dry && req.method != http.MethodGet && !strings.HasSuffix(req.path, "/grep") && !strings.HasSuffix(req.path, "/search") && !strings.HasSuffix(req.path, "/blocks/missing") &&
		!strings.HasSuffix(req.path, "/blocks/read") &&
		req.path != "/v1/join/preview" && req.path != "/v1/device/token"
	followed, waiting, stalled := false, false, false
	for pause := firstPause; ; pause = min(2*pause, longestPause) {
		var wait time.Duration
		var again bool
		at := c.to.Load()
		resp, release, err := c.attempt(ctx, at, req, stalled)
		cause := err
		if errors.Is(err, ErrIdentity) {
			release()
			return ErrIdentity
		}
		if err != nil {
			var op *net.OpError
			unsent := errors.As(err, &op) && op.Op == "dial"
			again = unsent || req.repeatable
			arrived = arrived || !unsent
			err = c.unreachable(err, arrived && writes)
		} else {
			keep := false
			switch {
			case resp.StatusCode >= 200 && resp.StatusCode < 300:
				keep, err = read(resp)
				var cut dropped
				if errors.As(err, &cut) {
					cause = cut.err
					again, arrived = req.repeatable, true
					err = c.unreachable(cut.err, writes)
				}
			default:
				switch resp.StatusCode {
				case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, http.StatusTooManyRequests:
					again = req.repeatable
					wait = retryAfter(resp.Header)
				}
				err = c.refusal(resp)
				var cut dropped
				if errors.As(err, &cut) {
					again, arrived = req.repeatable, true
					err = c.unreachable(cut.err, writes)
				}
			}
			if !keep {
				io.Copy(io.Discard, io.LimitReader(resp.Body, maxBodyDrain))
				resp.Body.Close()
			}
		}
		if release != nil {
			release()
		}
		if err == nil {
			c.arrived()
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var refusal *api.Error
		if errors.As(err, &refusal) && refusal.Code == api.CodeMoved {
			if followed {
				return loop()
			}
			if err := c.follow(at, refusal); err != nil {
				return err
			}
			followed, pause, deadline = true, firstPause/2, time.Now().Add(c.patience)
			continue
		}
		// The server says that nothing was done and that it is soon over.
		if errors.As(err, &refusal) && refusal.Moving && c.patience >= 0 {
			again = true
			if !waiting {
				waiting, deadline = true, time.Now().Add(max(c.patience, movePatience))
			}
		}
		if req.download && !stalled && errors.Is(cause, errStalled) {
			stalled = true
			if until := afterStall(); req.until.Before(until) {
				req.until = until
			}
		}
		wait = max(wait, pause/2+rand.N(pause/2))
		if at := time.Now().Add(wait); !again || at.After(deadline) && at.After(req.until) {
			return err
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

const maxBodyDrain = 64 << 10

func retryAfter(h http.Header) time.Duration {
	v := h.Get("Retry-After")
	if n, err := strconv.Atoi(v); err == nil {
		return time.Duration(min(max(n, 0), 3600)) * time.Second
	}
	if at, err := http.ParseTime(v); err == nil {
		return max(time.Until(at), 0)
	}
	return 0
}

func (c *conn) unreachable(cause error, mayHaveArrived bool) error {
	var cert *tls.CertificateVerificationError
	if errors.As(cause, &cert) {
		return api.Errorf(api.CodeUnavailable, "The certificate of %s is not trusted. Check the address and the server's certificate.", c.host())
	}
	err := api.Errorf(api.CodeUnavailable, "Cannot reach the Bonito server at %s. Check that it is running and that this computer can connect to it.", c.host())
	if mayHaveArrived {
		err = api.Errorf(api.CodeUnavailable, "Lost the connection to the Bonito server at %s, so the change may or may not be saved. Check before you try again.", c.host())
	}
	err.NoAnswer = true
	return err
}

func (c *conn) foreign(status int) error {
	code := api.CodeInvalid
	if status >= 500 {
		code = api.CodeUnavailable
	}
	err := api.Errorf(code, "%s answered %d %s, and not as a Bonito server. Check the server address and any proxy in front of it.", c.host(), status, http.StatusText(status))
	err.NoAnswer = status >= 500 // a proxy says so for a server that is gone
	return err
}

func (c *conn) refusal(resp *http.Response) error {
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		to, err := resp.Location()
		if err != nil {
			return c.foreign(resp.StatusCode)
		}
		return api.Errorf(api.CodeInvalid, "%s redirects to %s://%s. Use that as the server address if you trust it.", c.host(), to.Scheme, to.Host)
	}
	var body struct {
		Error *api.Error `json:"error"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRefusal+1))
	if err != nil {
		return dropped{err}
	}
	if len(data) > maxRefusal || json.Unmarshal(data, &body) != nil || body.Error == nil || body.Error.Code == "" {
		return c.foreign(resp.StatusCode)
	}
	return body.Error
}

func hasType(resp *http.Response, want string) bool {
	got, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return got == want
}

// roundTrip sends a request and decodes its JSON reply into out. A nil out
// expects no reply.
func (c *conn) roundTrip(ctx context.Context, req request, out any) error {
	return c.call(ctx, req, func(resp *http.Response) (bool, error) {
		if out == nil {
			if resp.StatusCode != http.StatusNoContent {
				return false, c.foreign(resp.StatusCode)
			}
			return false, nil
		}
		if !hasType(resp, "application/json") {
			return false, c.foreign(resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, maxReply))
		if err != nil {
			return false, dropped{err}
		}
		if json.Unmarshal(data, out) != nil {
			return false, c.foreign(resp.StatusCode)
		}
		return false, nil
	})
}

func fetch[T any](ctx context.Context, c *conn, req request) (T, error) {
	var out T
	if err := c.roundTrip(ctx, req, &out); err != nil {
		var zero T
		return zero, err
	}
	return out, nil
}

func post[T any](ctx context.Context, c *conn, path string, body any, repeatable bool) (T, error) {
	req, err := send(http.MethodPost, path, body)
	if err != nil {
		var zero T
		return zero, err
	}
	req.repeatable = repeatable
	return fetch[T](ctx, c, req)
}

func (c *conn) do(ctx context.Context, method, path string, body any) error {
	req, err := send(method, path, body)
	if err != nil {
		return err
	}
	return c.roundTrip(ctx, req, nil)
}

func drivePath(drive string) string { return "/v1/drives/" + seg(drive) }

func (c *conn) Me(ctx context.Context) (api.Me, error) {
	return fetch[api.Me](ctx, c, get("/v1/me", nil))
}

func (c *conn) Drives(ctx context.Context) ([]api.DriveInfo, error) {
	out, err := fetch[struct {
		Drives []api.DriveInfo `json:"drives"`
	}](ctx, c, get("/v1/drives", nil))
	return out.Drives, err
}

func (c *conn) CreateDrive(ctx context.Context, name string) (api.DriveInfo, error) {
	return post[api.DriveInfo](ctx, c, "/v1/drives", map[string]string{"name": name}, false)
}

func (c *conn) RenameDrive(ctx context.Context, drive, name string) error {
	return c.do(ctx, http.MethodPatch, drivePath(drive), map[string]string{"name": name})
}

func (c *conn) DeleteDrive(ctx context.Context, drive string) error {
	return c.do(ctx, http.MethodDelete, drivePath(drive), nil)
}

func (c *conn) Open(ctx context.Context, nameOrID string) (api.Drive, error) {
	info, err := fetch[api.DriveInfo](ctx, c, get(drivePath(nameOrID), nil))
	if err != nil {
		return nil, err
	}
	if info.ID == "" {
		return nil, c.foreign(http.StatusOK)
	}
	return &remote{c: c, path: drivePath(info.ID)}, nil
}

func (c *conn) Members(ctx context.Context, drive string) ([]api.Membership, error) {
	out, err := fetch[struct {
		Members []api.Membership `json:"members"`
	}](ctx, c, get(drivePath(drive)+"/members", nil))
	return out.Members, err
}

func (c *conn) SetMember(ctx context.Context, drive, user string, role api.Role) error {
	return c.do(ctx, http.MethodPut, drivePath(drive)+"/members/"+seg(user), map[string]api.Role{"role": role})
}

func (c *conn) RemoveMember(ctx context.Context, drive, user string) error {
	return c.do(ctx, http.MethodDelete, drivePath(drive)+"/members/"+seg(user), nil)
}

func (c *conn) Invites(ctx context.Context, drive string) ([]api.Invite, error) {
	out, err := fetch[struct {
		Invites []api.Invite `json:"invites"`
	}](ctx, c, get(drivePath(drive)+"/invites", nil))
	return out.Invites, err
}

func (c *conn) CreateInvite(ctx context.Context, drive string, role api.Role, ttl time.Duration) (api.Invite, error) {
	body := struct {
		Role api.Role      `json:"role"`
		TTL  time.Duration `json:"ttl"`
	}{role, ttl}
	return post[api.Invite](ctx, c, drivePath(drive)+"/invites", body, false)
}

func (c *conn) RevokeInvite(ctx context.Context, drive, invite string) error {
	return c.do(ctx, http.MethodDelete, drivePath(drive)+"/invites/"+seg(invite), nil)
}

func (c *conn) Tokens(ctx context.Context) ([]api.TokenInfo, error) {
	out, err := fetch[struct {
		Tokens []api.TokenInfo `json:"tokens"`
	}](ctx, c, get("/v1/tokens", nil))
	return out.Tokens, err
}

func (c *conn) CreateToken(ctx context.Context, req api.TokenRequest) (api.NewToken, error) {
	return post[api.NewToken](ctx, c, "/v1/tokens", req, false)
}

func (c *conn) ExtendToken(ctx context.Context, id string, ttl time.Duration) (api.TokenInfo, error) {
	req, err := send(http.MethodPatch, "/v1/tokens/"+seg(id), struct {
		TTL time.Duration `json:"ttl"`
	}{ttl})
	if err != nil {
		return api.TokenInfo{}, err
	}
	return fetch[api.TokenInfo](ctx, c, req)
}

func (c *conn) Users(ctx context.Context) ([]api.User, error) {
	out, err := fetch[struct {
		Users []api.User `json:"users"`
	}](ctx, c, get("/v1/users", nil))
	return out.Users, err
}

func (c *conn) RemoveUser(ctx context.Context, user string) error {
	return c.do(ctx, http.MethodDelete, "/v1/users/"+seg(user), nil)
}

func (c *conn) RevokeToken(ctx context.Context, id string) (api.Ended, error) {
	req, err := send(http.MethodDelete, "/v1/tokens/"+seg(id), nil)
	if err != nil {
		return api.Ended{}, err
	}
	return fetch[api.Ended](ctx, c, req)
}

// Provision allocates a drive and returns its single-use co-owner invitation.
func Provision(ctx context.Context, cfg Config, name string) (api.Invite, error) {
	return post[api.Invite](ctx, dial(cfg), "/v1/provision", map[string]string{"name": name}, false)
}
