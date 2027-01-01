package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
)

// A deployment may opt into one browser sign-in when the store is created.
// Keep the secret out of the database, the server config and every URL.
func (s *Server) configureSetup(code string) error {
	if code == "" {
		return nil
	}
	if len(code) < 32 || len(code) > 256 || strings.TrimSpace(code) != code {
		return errors.New("BONITO_SETUP_CODE needs a random value of 32 to 256 characters, without surrounding spaces")
	}
	sum := sha256.Sum256([]byte(code))
	s.setup = &sum
	return nil
}

// Browsers omit the default HTTPS port in Host and Origin even when the
// deployment's public URL includes it explicitly.
func httpsHost(host string) string {
	return strings.TrimSuffix(host, ":443")
}

func (s *Server) setupHost() string {
	p := s.Place()
	u, err := url.Parse(p.URL)
	if err != nil || u.Scheme != "https" || u.User != nil || p.Fingerprint != "" {
		return ""
	}
	return httpsHost(u.Host)
}

// SetupOwner makes the same local owner and recovery device with or without
// browser setup. A restart on an existing store never opens a new claim.
func (s *Server) SetupOwner(ctx context.Context, name, device string) (api.NewToken, error) {
	if s.setup == nil {
		return s.Store.Setup(ctx, name, device)
	}
	if s.setupHost() == "" {
		return api.NewToken{}, errors.New("BONITO_SETUP_CODE requires an HTTPS address. Use --url with your HTTPS proxy or --domain with your domain")
	}
	return s.Store.SetupWithBrowser(ctx, name, device)
}

func (in *signIn) setupAvailable(r *http.Request) (bool, error) {
	if in.s.setup == nil || !overTLS(r) || httpsHost(r.Host) == "" || !strings.EqualFold(httpsHost(r.Host), in.s.setupHost()) {
		return false, nil
	}
	return in.b.BrowserSetupPending(r.Context())
}

func (in *signIn) getSetup(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "no-store")
	available, err := in.setupAvailable(r)
	return reply(w, map[string]bool{"available": available}, err)
}

func (in *signIn) postSetup(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "no-store")
	if err := fromConsole(r); err != nil {
		return err
	}
	if available, err := in.setupAvailable(r); err != nil {
		return err
	} else if !available {
		return api.Errorf(api.CodeExists, "Browser setup is unavailable. Sign in to your drive instead.")
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := decode(w, r, maxSignIn, &body); err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(body.Code))
	if subtle.ConstantTimeCompare(sum[:], in.s.setup[:]) != 1 {
		return api.Errorf(api.CodeUnauthorized, "That setup code did not match. Copy BONITO_SETUP_CODE from your server's environment settings and try again.")
	}
	secret, err := in.b.ClaimBrowser(r.Context(), browserLabel(r))
	if err != nil {
		return err
	}
	cancelLogin(w, r)
	http.SetCookie(w, cookie(r, secret, sessionAge))
	return reply(w, map[string]bool{"ok": true}, nil)
}
