package server

import (
	"context"
	"net/http"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/store"
)

// routeStorage adds the addresses that show and change where large files are kept.
func (s *Server) routeStorage(mux *http.ServeMux, b Backend, st *store.Store) {
	handle := func(pattern string, answer func(w http.ResponseWriter, r *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			err := adminOnly(b, r)
			if err == nil {
				err = answer(w, r)
			}
			if err != nil {
				writeError(w, r, err)
			}
		})
	}
	show := func(w http.ResponseWriter, r *http.Request) error {
		if s.cfg.Cloud != nil {
			s.catchUp()
			now, err := s.sharedStorage(r.Context(), st)
			return reply(w, now, err)
		}
		now, err := st.Storage(r.Context())
		return reply(w, now, err)
	}
	handle("GET /v1/storage", show)
	handle("POST /v1/storage", func(w http.ResponseWriter, r *http.Request) error {
		var body struct {
			Bucket string           `json:"bucket"`
			Keys   store.BucketKeys `json:"keys"`
		}
		if err := decode(w, r, maxBody, &body); err != nil {
			return err
		}
		if body.Bucket == "" || body.Keys.ID == "" || body.Keys.Secret == "" {
			return api.Errorf(api.CodeInvalid, "Give the bucket and both of its keys.")
		}
		if err := st.LinkBucket(r.Context(), body.Bucket, body.Keys); err != nil {
			return err
		}
		return show(w, r)
	})
	handle("POST /v1/storage/limit", func(w http.ResponseWriter, r *http.Request) error {
		var body struct {
			Bytes int64 `json:"bytes"`
		}
		if err := decode(w, r, maxBody, &body); err != nil {
			return err
		}
		if body.Bytes < 1e9 || body.Bytes > 1e15 {
			return api.Errorf(api.CodeInvalid, "Large files need between 1 GB and 1000 TB of space on this computer.")
		}
		if err := st.KeepAtMost(r.Context(), body.Bytes); err != nil {
			return err
		}
		return show(w, r)
	})
}

// sharedStorage is what GET /v1/storage says of drives that several computers share.
type sharedStorage struct {
	Shared struct {
		cloud.State
		Name  string      `json:"name"`
		Space store.Space `json:"space"`
	} `json:"shared"`
}

func (s *Server) sharedStorage(ctx context.Context, st *store.Store) (now sharedStorage, err error) {
	now.Shared.State = *s.cloudState()
	now.Shared.Name = cloud.Name(now.Shared.Address)
	now.Shared.Space, err = st.Space(ctx)
	return now, err
}
