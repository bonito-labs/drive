package server

import (
	"net/http"

	"github.com/bonito-labs/drive/internal/api"
)

// steeringRoutes serves what others changed of the files that agents follow.
func steeringRoutes(_ *http.ServeMux, account func(string, accountFunc)) {
	handle := func(pattern string, h func(http.ResponseWriter, *http.Request, api.Steering) error) {
		account(pattern, func(w http.ResponseWriter, r *http.Request, a api.Account) error {
			d, err := a.Open(r.Context(), r.PathValue("d"))
			if err != nil {
				return err
			}
			steering, ok := d.(api.Steering)
			if !ok {
				return api.Errorf(api.CodeInvalid, "This server does not remember what you have seen.")
			}
			return h(w, r, steering)
		})
	}
	handle("GET /v1/drives/{d}/steering", func(w http.ResponseWriter, r *http.Request, d api.Steering) error {
		news, err := d.SteeringNews(r.Context())
		return reply(w, news, err)
	})
	type position struct {
		Seq int64 `json:"seq"`
	}
	handle("PUT /v1/drives/{d}/steering", func(w http.ResponseWriter, r *http.Request, d api.Steering) error {
		var body position
		if err := decode(w, r, maxBody, &body); err != nil {
			return err
		}
		return done(w, d.SawSteering(r.Context(), body.Seq))
	})
	// A separate address keeps older servers from treating this as a full acknowledgement.
	handle("PUT /v1/drives/{d}/steering/start", func(w http.ResponseWriter, r *http.Request, d api.Steering) error {
		s, ok := d.(api.SteeringStarter)
		if !ok {
			return api.Errorf(api.CodeInvalid, "This server cannot track changes from a folder view.")
		}
		var body position
		if err := decode(w, r, maxBody, &body); err != nil {
			return err
		}
		return done(w, s.StartSteering(r.Context(), body.Seq))
	})
}
