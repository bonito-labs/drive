package server

import (
	"net/http"

	"github.com/bonito-labs/drive/internal/api"
)

type draftsFunc func(http.ResponseWriter, *http.Request, api.Drafts, string) error

// maxAccept leaves room for the ids of all that one draft can change.
const maxAccept = 4 << 20

// draftRoutes serves the drafts of drives. In all but the first two addresses d is a draft.
func draftRoutes(account func(string, accountFunc)) {
	handle := func(pattern string, h draftsFunc) {
		account(pattern, func(w http.ResponseWriter, r *http.Request, a api.Account) error {
			drafts, ok := a.(api.Drafts)
			if !ok {
				return api.Errorf(api.CodeInvalid, "This server does not keep drafts.")
			}
			return h(w, r, drafts, r.PathValue("d"))
		})
	}
	handle("GET /v1/drives/{d}/drafts", func(w http.ResponseWriter, r *http.Request, a api.Drafts, drive string) error {
		all, err := a.Drafts(r.Context(), drive)
		return replyList(w, "drafts", all, err)
	})
	handle("POST /v1/drives/{d}/drafts", func(w http.ResponseWriter, r *http.Request, a api.Drafts, drive string) error {
		var req api.DraftRequest
		if err := decode(w, r, maxBody, &req); err != nil {
			return err
		}
		draft, err := a.CreateDraft(r.Context(), drive, req)
		return reply(w, draft, err)
	})
	handle("GET /v1/drives/{d}/review", func(w http.ResponseWriter, r *http.Request, a api.Drafts, draft string) error {
		review, err := a.ReviewDraft(r.Context(), draft)
		return reply(w, review, err)
	})
	handle("POST /v1/drives/{d}/update", func(w http.ResponseWriter, r *http.Request, a api.Drafts, draft string) error {
		review, err := a.UpdateDraft(r.Context(), draft)
		return reply(w, review, err)
	})
	handle("POST /v1/drives/{d}/ask", func(w http.ResponseWriter, r *http.Request, a api.Drafts, draft string) error {
		asker, ok := a.(api.DraftAsker)
		if !ok {
			return api.Errorf(api.CodeInvalid, "This server does not support review requests.")
		}
		var body map[string]*int64
		if err := decode(w, r, maxBody, &body); err != nil {
			return err
		}
		if body["seq"] == nil {
			return api.Errorf(api.CodeInvalid, "Send the draft version in seq.")
		}
		req := api.AskRequest{Seq: *body["seq"]}
		if len(body) > 1 {
			if len(body) != 2 || body["round"] == nil {
				return api.Errorf(api.CodeInvalid, "Send only seq and an optional round number.")
			}
			req.Round = *body["round"]
		}
		return done(w, asker.AskDraft(r.Context(), draft, req))
	})
	handle("POST /v1/drives/{d}/accept", func(w http.ResponseWriter, r *http.Request, a api.Drafts, draft string) error {
		var req api.AcceptRequest
		if err := decode(w, r, maxAccept, &req); err != nil {
			return err
		}
		accepted, err := a.AcceptDraft(r.Context(), draft, req)
		return reply(w, accepted, err)
	})
	handle("POST /v1/drives/{d}/drop-unused", func(w http.ResponseWriter, r *http.Request, a api.Drafts, draft string) error {
		cleaner, ok := a.(api.DraftCleaner)
		if !ok {
			return api.Errorf(api.CodeInvalid, "This server cannot clean up unused drafts.")
		}
		return done(w, cleaner.DropUnusedDraft(r.Context(), draft))
	})
	handle("POST /v1/drives/{d}/drop", func(w http.ResponseWriter, r *http.Request, a api.Drafts, draft string) error {
		return done(w, a.DropDraft(r.Context(), draft))
	})
	handle("POST /v1/drives/{d}/reopen", func(w http.ResponseWriter, r *http.Request, a api.Drafts, draft string) error {
		return done(w, a.ReopenDraft(r.Context(), draft))
	})
}
