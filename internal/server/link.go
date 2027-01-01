package server

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/web"
)

// sharedLinkPlace snapshots the address before issuing a file or follower
// link. An outage must never turn a remote link into a loopback address.
func (s *Server) sharedLinkPlace() (Place, error) {
	s.net.mu.Lock()
	defer s.net.mu.Unlock()
	if r := s.net.relay; r != nil && !r.connected {
		return Place{}, api.Errorf(api.CodeUnavailable, "The relay is disconnected. Bonito is retrying. Run bonito reach and try again when the relay reconnects.")
	}
	s.refreshPlaceLocked()
	return s.Place(), nil
}

// linkRoutes serves the links of a drive to those who may use it.
func (s *Server) linkRoutes(_ *http.ServeMux, account func(string, accountFunc)) {
	handle := func(pattern string, h func(http.ResponseWriter, *http.Request, api.Links) error) {
		account(pattern, func(w http.ResponseWriter, r *http.Request, a api.Account) error {
			d, err := a.Open(r.Context(), r.PathValue("d"))
			if err != nil {
				return err
			}
			links, ok := d.(api.Links)
			if !ok {
				return api.Errorf(api.CodeInvalid, "This server does not give out links.")
			}
			return h(w, r, links)
		})
	}
	handle("GET /v1/drives/{d}/links", func(w http.ResponseWriter, r *http.Request, links api.Links) error {
		all, err := links.Links(r.Context())
		return replyList(w, "links", all, err)
	})
	handle("POST /v1/drives/{d}/links", func(w http.ResponseWriter, r *http.Request, links api.Links) error {
		var req api.LinkRequest
		if err := decode(w, r, maxBody, &req); err != nil {
			return err
		}
		p, err := s.sharedLinkPlace()
		if err != nil {
			return err
		}
		link, err := links.CreateLink(r.Context(), req)
		if err == nil {
			link.URL, link.Fingerprint = strings.TrimRight(p.URL, "/")+link.URL, p.Fingerprint
		}
		return reply(w, link, err)
	})
	handle("DELETE /v1/drives/{d}/links/{id}", func(w http.ResponseWriter, r *http.Request, links api.Links) error {
		return done(w, links.RevokeLink(r.Context(), r.PathValue("id")))
	})
}

// openLink gives the file of a link to whoever has it. No cookie or token is
// looked at, and nothing here may log the address, which holds the secret.
func (s *Server) openLink(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	refuse := func(status int, text string) {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		io.WriteString(w, text+"\n")
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		refuse(http.StatusMethodNotAllowed, "A link can only be read. Use GET or HEAD.")
		return
	}
	link, err := s.Store.Linked(r.Context(), r.PathValue("secret"))
	var refusal *api.Error
	if errors.As(err, &refusal) {
		refuse(http.StatusNotFound, "This link does not work. It may have ended; ask whoever sent it for a new one.")
		return
	}
	if err == nil {
		web.FileHeaders(h, link.Name, false)
		h.Set("Cache-Control", "private, no-store")
		if link.Rev != 0 {
			h.Set("Cache-Control", "private, no-cache")
		}
		h.Set("ETag", `"`+link.File.Entry.CID+`"`)
		var broke error
		if broke, err = sendFile(w, r, link, link.File); broke != nil {
			if r.Context().Err() == nil && !errors.As(broke, &refusal) {
				slog.Error("sending a linked file", "error", broke)
			}
			// Returning could end the reply as if it were whole.
			panic(http.ErrAbortHandler)
		}
	}
	if err != nil {
		if r.Context().Err() == nil {
			slog.Error("opening a link", "error", err)
		}
		refuse(http.StatusInternalServerError, "The server could not do that. Try again.")
	}
}
