package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
	"github.com/bonito-labs/drive/internal/store"
)

type authorizationRequest struct {
	client                     mcpClient
	state, challenge, resource string
	write                      bool
	expires                    time.Time
}

type authorizationCode struct {
	request authorizationRequest
	account *store.Account
	grant   api.Grant
}

// Repeated parameters are ambiguous between the browser, client and server.
func singleValues(q url.Values) bool {
	for _, values := range q {
		if len(values) != 1 {
			return false
		}
	}
	return true
}

func (o *mcpAuthorization) authorize(w http.ResponseWriter, r *http.Request, origin string) {
	if len(r.URL.RawQuery) > maxSignIn {
		oauthError(w, "invalid_request")
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || !singleValues(q) || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" {
		oauthError(w, "invalid_request")
		return
	}
	c, ok := o.client(q.Get("redirect_uri"))
	challenge := q.Get("code_challenge")
	digest, err := base64.RawURLEncoding.Strict().DecodeString(challenge)
	if !ok || c.id != q.Get("client_id") || err != nil || len(digest) != sha256.Size || len(challenge) != 43 {
		oauthError(w, "invalid_request")
		return
	}
	if q.Get("resource") != origin+"/mcp" {
		oauthError(w, "invalid_target")
		return
	}
	now := o.server.now()
	ask := authorizationRequest{client: c, state: q.Get("state"), resource: q.Get("resource"), challenge: challenge, expires: now.Add(loginAge)}
	for _, scope := range strings.Fields(q.Get("scope")) {
		switch scope {
		case readScope:
		case writeScope:
			ask.write = true
		default:
			oauthError(w, "invalid_scope")
			return
		}
	}
	key := o.requests.add(ask, now, loginAge)
	if key == "" {
		oauthError(w, "temporarily_unavailable")
		return
	}
	// Keep client metadata and OAuth state out of the console's address.
	http.Redirect(w, r, "/agent-access#"+key, http.StatusSeeOther)
}

func (o *mcpAuthorization) browser(r *http.Request) (*store.Account, error) {
	if r.Method == http.MethodPost {
		if err := fromConsole(r); err != nil {
			return nil, err
		}
	}
	if sessionOf(r) == "" {
		return nil, api.Errorf(api.CodeUnauthorized, "Sign in to review this request.")
	}
	return o.store.SessionAccount(sessionOf(r), "")
}

func (o *mcpAuthorization) ticket(key, origin string, take bool) (authorizationRequest, error) {
	ask, ok := o.requests.find(key, o.server.now(), take, func(a authorizationRequest) bool { return a.resource == origin+"/mcp" })
	if !ok {
		return authorizationRequest{}, api.Errorf(api.CodeNotFound, "This request expired or was already answered. Start the connection again.")
	}
	return ask, nil
}

func (o *mcpAuthorization) request(w http.ResponseWriter, r *http.Request, origin string) {
	if _, err := o.browser(r); err != nil {
		writeError(w, r, err)
		return
	}
	ask, err := o.ticket(r.URL.Query().Get("ticket"), origin, false)
	if err != nil {
		writeError(w, r, err)
		return
	}
	_ = reply(w, map[string]any{"client": ask.client.name, "redirect_uri": ask.client.redirect, "expires": ask.expires, "write": ask.write}, nil)
}

type agentDecision struct {
	Ticket string `json:"ticket"`
	Allow  *bool  `json:"allow"`
	Drive  string `json:"drive"`
	Folder string `json:"folder"`
	Write  bool   `json:"write"`
}

// Pin the folder ID at approval. Renaming or replacing a folder between
// approval and code redemption must not silently substitute another folder.
func (d agentDecision) grant(r *http.Request, a *store.Account, ask authorizationRequest) (api.Grant, error) {
	var none api.Grant
	if d.Drive == "" || (d.Write && !ask.write) {
		return none, api.Errorf(api.CodeInvalid, "Choose a drive and permissions the client requested.")
	}
	drive, err := a.Open(r.Context(), d.Drive)
	if err != nil {
		return none, api.Errorf(api.CodeInvalid, "Choose a drive you still have access to.")
	}
	info, err := drive.Info(r.Context())
	if err != nil {
		return none, err
	}
	if info.ID != d.Drive || info.Draft != "" || d.Write && !info.Write {
		return none, api.Errorf(api.CodeInvalid, "This drive cannot grant that access. Check the drive and permissions.")
	}
	g := api.Grant{Drive: info.ID, Write: d.Write}
	if d.Folder != "" {
		folder, err := names.Clean(d.Folder)
		if err != nil || folder == "" || folder != d.Folder {
			return none, api.Errorf(api.CodeInvalid, "Enter a folder path relative to the drive.")
		}
		entry, err := drive.Stat(r.Context(), folder)
		if err != nil || entry.Kind != api.Folder || entry.ID == "" {
			return none, api.Errorf(api.CodeInvalid, "Choose an existing folder in this drive.")
		}
		g.Folder, g.FolderID = folder, entry.ID
	}
	return g, nil
}

func (o *mcpAuthorization) decide(w http.ResponseWriter, r *http.Request, origin string) {
	a, err := o.browser(r)
	if err != nil {
		writeError(w, r, err)
		return
	}
	var d agentDecision
	if err := decode(w, r, maxSignIn, &d); err != nil {
		writeError(w, r, err)
		return
	}
	if d.Allow == nil {
		writeError(w, r, api.Errorf(api.CodeInvalid, "Choose allow or decline."))
		return
	}
	ask, err := o.ticket(d.Ticket, origin, false)
	if err != nil {
		writeError(w, r, err)
		return
	}
	var grant api.Grant
	if *d.Allow {
		grant, err = d.grant(r, a, ask)
		if err != nil {
			writeError(w, r, err)
			return
		}
	}
	if _, err := o.ticket(d.Ticket, origin, true); err != nil {
		writeError(w, r, err)
		return
	}
	q := url.Values{}
	if ask.state != "" {
		q.Set("state", ask.state)
	}
	if *d.Allow {
		code := o.codes.add(authorizationCode{ask, a, grant}, o.server.now(), time.Minute)
		if code == "" {
			q.Set("error", "temporarily_unavailable")
		} else {
			q.Set("code", code)
		}
	} else {
		q.Set("error", "access_denied")
	}
	_ = reply(w, map[string]string{"url": ask.client.redirect + "?" + q.Encode()}, nil)
}

func validVerifier(v string) bool {
	if len(v) < 43 || len(v) > 128 {
		return false
	}
	for _, c := range v {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.ContainsRune("-._~", c) {
			continue
		}
		return false
	}
	return true
}

func (o *mcpAuthorization) exchange(w http.ResponseWriter, r *http.Request, origin string) {
	w.Header().Set("Pragma", "no-cache")
	if !oauthForm(w, r, "application/x-www-form-urlencoded") {
		return
	}
	if err := r.ParseForm(); err != nil || !singleValues(r.PostForm) || r.Header.Get("Authorization") != "" || r.PostForm.Has("client_secret") {
		oauthError(w, "invalid_request")
		return
	}
	q := r.PostForm
	if q.Get("grant_type") != "authorization_code" {
		oauthError(w, "unsupported_grant_type")
		return
	}
	if q.Get("resource") != origin+"/mcp" {
		oauthError(w, "invalid_target")
		return
	}
	v := q.Get("code_verifier")
	if !validVerifier(v) {
		oauthError(w, "invalid_grant")
		return
	}
	challenge := oauth2.S256ChallengeFromVerifier(v)
	c, ok := o.codes.find(q.Get("code"), o.server.now(), true, func(c authorizationCode) bool {
		a := c.request
		return a.client.id == q.Get("client_id") && a.client.redirect == q.Get("redirect_uri") &&
			a.resource == q.Get("resource") && subtle.ConstantTimeCompare([]byte(a.challenge), []byte(challenge)) == 1
	})
	if !ok {
		oauthError(w, "invalid_grant")
		return
	}
	// No token is minted on browser approval alone. The same session must
	// still be valid, and the client must present the original PKCE verifier.
	token, err := c.account.CreateMCPAccess(r.Context(), c.request.resource, c.request.client.name, c.grant)
	if err != nil {
		oauthError(w, "invalid_grant")
		return
	}
	scope := readScope
	if c.grant.Write {
		scope += " " + writeScope
	}
	oauthReply(w, http.StatusOK, map[string]any{
		"access_token": token.Secret, "token_type": "Bearer", "expires_in": int64(token.Info.Expires.Sub(token.Info.Created) / time.Second), "scope": scope,
	})
}
