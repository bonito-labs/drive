package server

import (
	"net/http"

	"github.com/bonito-labs/drive/internal/api"
)

type shareState struct {
	Relay           bool   `json:"relay,omitempty"`
	RelayConnected  bool   `json:"relay_connected"`
	RelayRemembered bool   `json:"relay_remembered,omitempty"`
	Share           bool   `json:"share"`
	URL             string `json:"url"`
	Fingerprint     string `json:"fingerprint,omitempty"`
}

// routeShare adds the addresses that show and change who can reach the server.
func (s *Server) routeShare(mux *http.ServeMux, b Backend) {
	handle := func(pattern string, change bool) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			if err := s.answerShare(w, r, b, change); err != nil {
				writeError(w, r, err)
			}
		})
	}
	handle("GET /v1/server", false)
	handle("POST /v1/server", true)
}

func (s *Server) answerShare(w http.ResponseWriter, r *http.Request, b Backend, change bool) error {
	if err := adminOnly(b, r); err != nil {
		return err
	}
	if change {
		var body struct {
			Share *bool `json:"share"`
		}
		if err := decode(w, r, maxBody, &body); err != nil {
			return err
		}
		if body.Share == nil {
			return api.Errorf(api.CodeInvalid, "Say share: true or share: false.")
		}
		if _, err := s.Share(r.Context(), *body.Share); err != nil {
			return err
		}
	}
	// Keep the advertised address, pin and sharing mode from the same update.
	s.net.mu.Lock()
	s.refreshPlaceLocked()
	p := s.Place()
	state := shareState{
		Relay: s.net.opt.Relay != nil, RelayConnected: s.net.relay != nil && s.net.relay.connected,
		RelayRemembered: s.net.rememberRelay,
		Share:           s.net.lan != nil, URL: p.URL, Fingerprint: p.Fingerprint,
	}
	s.net.mu.Unlock()
	return reply(w, state, nil)
}

// adminOnly refuses anyone but the server's admin, and what the admin gave less access.
func adminOnly(b Backend, r *http.Request) error {
	a, err := authorize(b, r)
	if err != nil {
		return err
	}
	me, err := a.Me(r.Context())
	if err != nil {
		return err
	}
	if !me.User.Admin || me.Token.Kind != api.DeviceToken || len(me.Token.Grants) > 0 {
		return api.Errorf(api.CodeForbidden, "Only the server's admin, on a computer they signed in on, can do this.")
	}
	return nil
}
