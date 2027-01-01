package server

import (
	"context"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/store"
)

const (
	sessionCookie = "bonito_session"
	sessionAge    = 30 * 24 * time.Hour
	maxSignIn     = 16 << 10
)

// serverBackend is the store as /v1 sees it: browsers can sign in with a
// cookie, and invites carry the server's address.
type serverBackend struct {
	storeBackend
	s *Server
}

type signedIn struct {
	*store.Account
	s *Server
}

func (a signedIn) Open(ctx context.Context, drive string) (api.Drive, error) {
	return a.s.live.open(ctx, a.Account, drive)
}

// storageTrouble is all that agents and guests hear. The rest names the storage.
const storageTrouble = "This server cannot reach its shared storage now." + cloud.StillWorks

func (a signedIn) Me(ctx context.Context) (api.Me, error) {
	me, err := a.Account.Me(ctx)
	if a.s.cfg.Cloud != nil {
		me.Server.Shared, me.Server.Notice = true, a.s.cfg.Cloud.State().Message
		if me.Server.Notice != "" && !(me.User.Admin && me.Token.Kind == api.DeviceToken) {
			me.Server.Notice = storageTrouble
		}
	}
	return me, err
}

func (a signedIn) CreateInvite(ctx context.Context, drive string, role api.Role, ttl time.Duration) (api.Invite, error) {
	place, err := a.s.sharedLinkPlace()
	if err != nil {
		return api.Invite{}, err
	}
	invite, err := a.Account.CreateInvite(ctx, drive, role, ttl)
	if err == nil {
		invite.URL = place.link("join", invite.URL)
	}
	return invite, err
}

func (b serverBackend) Account(secret, session string) (api.Account, error) {
	a, err := b.Store.Account(secret, session)
	if err != nil {
		return nil, err
	}
	return signedIn{a, b.s}, nil
}

func (b serverBackend) SessionAccount(r *http.Request, cookie, session string) (api.Account, error) {
	if err := b.s.knownHost(r); err != nil {
		return nil, err
	}
	a, err := b.Store.SessionAccount(cookie, session)
	if err != nil {
		return nil, err
	}
	if r.Pattern == "GET /v1/me" && r.URL.Query().Has("look") {
		b.s.catchUp()
	}
	return signedIn{a, b.s}, nil
}

// knownHost refuses a name that was made to point at this server, which is how
// a web page elsewhere would get a browser to talk to it (DNS rebinding).
func (s *Server) knownHost(r *http.Request) error {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if _, err := netip.ParseAddr(host); err == nil || host == "localhost" || strings.HasSuffix(host, ".local") {
		return nil
	}
	place := s.Place().URL
	if u, err := url.Parse(place); err == nil && strings.EqualFold(u.Hostname(), host) {
		return nil
	}
	// A client stream can outlive the standby connections that accept new
	// clients. Keep answering existing TLS sessions during a reconnect.
	if r.TLS != nil {
		s.net.mu.Lock()
		defer s.net.mu.Unlock()
		if s.net.relay != nil && s.net.opt.Relay != nil {
			relayHost, _, _ := net.SplitHostPort(s.net.opt.Relay.Public)
			if strings.EqualFold(relayHost, host) {
				return nil
			}
		}
	}
	return api.Errorf(api.CodeForbidden, "This server does not answer to the name %q. Open it at %s instead.", host, place)
}

func peer(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// client is the address a request came from. Behind a proxy that is the last
// one in X-Forwarded-For, which the proxy wrote; the caller can write the others.
func (s *Server) client(r *http.Request) string {
	direct := peer(r)
	if !s.behindProxy.Load() {
		return direct
	}
	if ip, err := netip.ParseAddr(direct); err != nil || !ip.Unmap().IsLoopback() && !ip.Unmap().IsPrivate() {
		return direct
	}
	sent := r.Header.Values("X-Forwarded-For")
	if len(sent) == 0 {
		return direct
	}
	last := sent[len(sent)-1]
	last = strings.TrimSpace(last[strings.LastIndexByte(last, ',')+1:])
	if with, err := netip.ParseAddrPort(last); err == nil {
		return with.Addr().Unmap().WithZone("").String()
	}
	if ip, err := netip.ParseAddr(last); err == nil {
		return ip.Unmap().WithZone("").String()
	}
	return direct
}

// subnet is what the limit on tries is for: one IPv4 address, or an IPv6 /64,
// which one computer has all of.
func subnet(address string) string {
	ip, err := netip.ParseAddr(address)
	if err != nil || ip.Unmap().Is4() {
		return address
	}
	p, err := ip.Prefix(64)
	if err != nil {
		return address
	}
	return p.String()
}

// encrypted marks a request that came to the server's https address through a proxy.
type encrypted struct{}

// overTLS also believes a proxy on this machine that ends TLS itself.
func overTLS(r *http.Request) bool {
	if r.TLS != nil || r.Context().Value(encrypted{}) != nil {
		return true
	}
	ip, err := netip.ParseAddr(peer(r))
	return err == nil && ip.Unmap().IsLoopback() && r.Header.Get("X-Forwarded-Proto") == "https"
}

// fromConsole refuses a request that a page on another origin could have made
// a browser send, cookie and all.
func fromConsole(r *http.Request) error {
	origin, expected := r.Header.Get("Origin"), "http://"+r.Host
	if overTLS(r) {
		expected = "https://" + r.Host
		if !strings.EqualFold(origin, expected) {
			expected = "https://" + httpsHost(r.Host)
		}
	}
	if r.Header.Get("Bonito-Console") != "1" || !strings.EqualFold(origin, expected) {
		return api.Errorf(api.CodeForbidden, "This request did not come from this server's own pages. Reload the page and try again.")
	}
	return nil
}

func cookie(r *http.Request, value string, age time.Duration) *http.Cookie {
	c := &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", MaxAge: int(age / time.Second),
		HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: overTLS(r),
	}
	if age < 0 {
		c.MaxAge = -1
	}
	return c
}

func sessionOf(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	return c.Value
}

// browserLabel names the token a browser gets.
func browserLabel(r *http.Request) string {
	agent := r.UserAgent()
	if strings.Contains(agent, "BonitoDrive/") {
		return "Bonito Drive on Mac"
	}
	for _, os := range [][2]string{
		{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"}, {"CrOS", "ChromeOS"},
		{"Mac OS X", "Mac"}, {"Windows", "Windows"}, {"Linux", "Linux"},
	} {
		if strings.Contains(agent, os[0]) {
			return "Browser on " + os[1]
		}
	}
	return "Browser"
}

const (
	burst        = 30
	perSecond    = 3
	maxAddresses = 4096
)

type bucket struct {
	left float64
	at   time.Time
}

// limiter is a token bucket for each address that has no account yet.
type limiter struct {
	mu sync.Mutex
	by map[string]bucket
}

// wait takes one request from an address's bucket, or says how long until there is one.
func (l *limiter) wait(address string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.by == nil {
		l.by = map[string]bucket{}
	}
	full := func(b bucket) float64 { return min(burst, b.left+now.Sub(b.at).Seconds()*perSecond) }
	b, ok := l.by[address]
	if !ok {
		if len(l.by) >= maxAddresses {
			for other, b := range l.by {
				if full(b) == burst {
					delete(l.by, other)
				}
			}
		}
		for other := range l.by {
			if len(l.by) < maxAddresses {
				break
			}
			delete(l.by, other)
		}
		b = bucket{burst, now}
	}
	b.left, b.at = full(b), now
	var wait time.Duration
	if b.left >= 1 {
		b.left--
	} else {
		wait = time.Duration((1 - b.left) / perSecond * float64(time.Second))
	}
	l.by[address] = b
	return wait
}

type signIn struct {
	s     *Server
	b     serverBackend
	limit limiter
}

func (s *Server) signInRoutes(b serverBackend) func(*http.ServeMux, func(string, accountFunc)) {
	in := &signIn{s: s, b: b}
	return func(mux *http.ServeMux, account func(string, accountFunc)) {
		open := func(pattern string, h func(http.ResponseWriter, *http.Request) error) {
			mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
				err := s.knownHost(r)
				if err == nil {
					if wait := in.limit.wait(subnet(s.client(r)), s.now()); wait > 0 {
						w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
						err = api.Errorf(api.CodeRateLimited, "Too many tries from this address. Wait a moment, then try again.")
					} else {
						err = h(w, r)
					}
				}
				if err != nil {
					writeError(w, r, err)
				}
			})
		}
		open("GET /v1/setup", in.getSetup)
		open("POST /v1/setup", in.postSetup)
		open("POST /v1/session", in.postSession)
		open("POST /v1/device", in.postDevice)
		open("POST /v1/device/token", in.postDeviceToken)
		open("POST /v1/join/preview", in.postPreview)
		open("POST /v1/join", in.postJoin)
		mux.HandleFunc("DELETE /v1/session", in.deleteSession)
		account("POST /v1/provision", in.provision)
		account("POST /v1/session/links", in.postLink)
		account("GET /v1/device/{code}", in.getDevice)
		account("POST /v1/device/{code}", in.decideDevice)
	}
}

// setSession gives the browser a cookie for a token made for it, and ends the one it had.
func (in *signIn) setSession(w http.ResponseWriter, r *http.Request, token string) error {
	secret, err := in.b.NewSession(r.Context(), token)
	if err != nil {
		return err
	}
	if old := sessionOf(r); old != "" {
		if err := in.b.EndSession(r.Context(), old); err != nil {
			return err
		}
	}
	cancelLogin(w, r)
	http.SetCookie(w, cookie(r, secret, sessionAge))
	return nil
}

func (in *signIn) postSession(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Code  string `json:"code"`
		Token string `json:"token"`
		Label string `json:"label"`
		As    string `json:"as"` // the person who is signed in already
	}
	if err := decode(w, r, maxSignIn, &body); err != nil {
		return err
	}
	console := r.Header.Get("Bonito-Console") == "1"
	if console {
		if err := fromConsole(r); err != nil {
			return err
		}
		if body.Label == "" {
			body.Label = browserLabel(r)
		}
	}
	var made api.NewToken
	var err error
	switch {
	case body.Code != "" && body.Token == "":
		made, err = in.b.RedeemLink(r.Context(), body.Code, body.Label, body.As)
	case body.Token != "" && body.Code == "" && console:
		// The browser gets its own token, so that signing it out ends nothing else.
		var a *store.Account
		if a, err = in.b.Store.Account(body.Token, ""); err == nil {
			made, err = a.CreateToken(r.Context(), api.TokenRequest{Label: body.Label, Kind: api.DeviceToken})
		}
	default:
		return api.Errorf(api.CodeInvalid, "Send the code from a sign-in link.")
	}
	if err != nil {
		return err
	}
	if !console {
		return reply(w, map[string]api.NewToken{"token": made}, nil)
	}
	return done(w, in.setSession(w, r, made.Info.ID))
}

func (in *signIn) deleteSession(w http.ResponseWriter, r *http.Request) {
	err := in.s.knownHost(r)
	if err == nil {
		err = fromConsole(r)
	}
	if err == nil {
		err = in.b.EndSession(r.Context(), sessionOf(r))
	}
	if err != nil {
		writeError(w, r, err)
		return
	}
	cancelLogin(w, r)
	http.SetCookie(w, cookie(r, "", -1))
	w.WriteHeader(http.StatusNoContent)
}

func (in *signIn) postLink(w http.ResponseWriter, r *http.Request, a api.Account) error {
	var body struct {
		TTL time.Duration `json:"ttl"`
	}
	if r.ContentLength != 0 {
		if err := decode(w, r, maxSignIn, &body); err != nil {
			return err
		}
	}
	// The console makes links for another browser. The local CLI also
	// uses this endpoint for bonito open, which works during an outage.
	place, err := in.s.sharedLinkPlace()
	if err != nil {
		if r.Header.Get("Bonito-Console") == "1" {
			return err
		}
		place = in.s.Place()
	}
	code, expires, err := a.(signedIn).SignInLink(r.Context(), body.TTL)
	if err != nil {
		return err
	}
	return reply(w, api.SignInLink{URL: place.link("signin", code), Expires: expires}, nil)
}

func (in *signIn) postDevice(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Label string `json:"label"`
	}
	if err := decode(w, r, maxSignIn, &body); err != nil {
		return err
	}
	start, err := in.b.StartDevice(r.Context(), body.Label, in.s.client(r))
	if err != nil {
		return err
	}
	start.URL = in.s.link("device", start.UserCode)
	return reply(w, start, nil)
}

func (in *signIn) postDeviceToken(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		DeviceCode string `json:"device_code"`
	}
	if err := decode(w, r, maxSignIn, &body); err != nil {
		return err
	}
	made, err := in.b.PollDevice(r.Context(), body.DeviceCode)
	return reply(w, made, err)
}

func (in *signIn) getDevice(w http.ResponseWriter, r *http.Request, a api.Account) error {
	d, err := a.(signedIn).Device(r.Context(), r.PathValue("code"))
	return reply(w, d, err)
}

func (in *signIn) decideDevice(w http.ResponseWriter, r *http.Request, a api.Account) error {
	var body struct {
		Approve *bool `json:"approve"`
	}
	if err := decode(w, r, maxSignIn, &body); err != nil {
		return err
	}
	if body.Approve == nil {
		return api.Errorf(api.CodeInvalid, "Say approve: true to let the computer in, or approve: false to refuse it.")
	}
	return done(w, a.(signedIn).DecideDevice(r.Context(), r.PathValue("code"), *body.Approve))
}

func (in *signIn) postPreview(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Code string `json:"code"`
	}
	if err := decode(w, r, maxSignIn, &body); err != nil {
		return err
	}
	p, err := in.b.PreviewInvite(r.Context(), body.Code)
	return reply(w, p, err)
}

func (in *signIn) postJoin(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Code  string `json:"code"`
		Name  string `json:"name"`
		Label string `json:"label"`
	}
	if err := decode(w, r, maxSignIn, &body); err != nil {
		return err
	}
	// A token that does not work is refused, so that nobody becomes a new person by mistake.
	var as *store.Account
	if r.Header.Get("Authorization") != "" || sessionOf(r) != "" {
		a, err := authorize(in.b, r)
		switch {
		case err == nil:
			as = a.(signedIn).Account
		case r.Header.Get("Authorization") != "" || api.CodeOf(err) != api.CodeUnauthorized:
			return err
		}
	}
	console := r.Header.Get("Bonito-Console") == "1"
	label := body.Label
	switch {
	case console && as != nil:
		label = ""
	case console:
		if err := fromConsole(r); err != nil {
			return err
		}
		if label == "" {
			label = browserLabel(r)
		}
	case label == "":
		label = "Joined by invite"
	}
	info, made, err := in.b.Join(r.Context(), body.Code, as, body.Name, label)
	if err != nil {
		return err
	}
	joined := api.Joined{Drive: info}
	switch {
	case !console:
		joined.Token = &made
	case as == nil:
		if err := in.setSession(w, r, made.Info.ID); err != nil {
			return err
		}
	}
	return reply(w, joined, nil)
}

// provision is for the operator of a persistent, reachable drive server.
func (in *signIn) provision(w http.ResponseWriter, r *http.Request, a api.Account) error {
	var body nameBody
	if err := decode(w, r, maxBody, &body); err != nil {
		return err
	}
	in.s.refreshPlace()
	p := in.s.Place()
	// LAN and relay sharing both advertise HTTPS with a pinned drive key.
	// Only a configured domain or public HTTPS endpoint is suitable here.
	if p.Fingerprint != "" || !strings.HasPrefix(p.URL, "https://") {
		return api.Errorf(api.CodeInvalid, "Configure a server domain or public HTTPS endpoint before provisioning a workspace. LAN and relay sharing require the host computer to stay online.")
	}
	invite, err := a.(signedIn).Provision(r.Context(), body.Name)
	if err != nil {
		return err
	}
	invite.URL = p.link("join", invite.URL)
	w.Header().Set("Cache-Control", "no-store")
	return reply(w, invite, nil)
}
