package client

import (
	"context"
	"net/http"

	"github.com/bonito-labs/drive/internal/api"
)

var (
	_ api.Drafts     = (*conn)(nil)
	_ api.DraftAsker = (*conn)(nil)
)

func (c *conn) Drafts(ctx context.Context, drive string) ([]api.Draft, error) {
	out, err := fetch[struct {
		Drafts []api.Draft `json:"drafts"`
	}](ctx, c, get(drivePath(drive)+"/drafts", nil))
	return out.Drafts, err
}

func (c *conn) CreateDraft(ctx context.Context, drive string, req api.DraftRequest) (api.Draft, error) {
	return post[api.Draft](ctx, c, drivePath(drive)+"/drafts", req, false)
}

func (c *conn) ReviewDraft(ctx context.Context, draft string) (api.DraftReview, error) {
	return fetch[api.DraftReview](ctx, c, get(drivePath(draft)+"/review", nil))
}

func (c *conn) UpdateDraft(ctx context.Context, draft string) (api.DraftReview, error) {
	return post[api.DraftReview](ctx, c, drivePath(draft)+"/update", nil, true)
}

func (c *conn) AskDraft(ctx context.Context, draft string, req api.AskRequest) error {
	return c.do(ctx, http.MethodPost, drivePath(draft)+"/ask", req)
}

func (c *conn) AcceptDraft(ctx context.Context, draft string, req api.AcceptRequest) (api.Acceptance, error) {
	// The key makes sending it again safe.
	return post[api.Acceptance](ctx, c, drivePath(draft)+"/accept", req, true)
}

// Use a separate route so older servers cannot mistake this for an unconditional drop.
func (c *conn) DropUnusedDraft(ctx context.Context, draft string) error {
	return c.do(ctx, http.MethodPost, drivePath(draft)+"/drop-unused", nil)
}

func (c *conn) DropDraft(ctx context.Context, draft string) error {
	return c.do(ctx, http.MethodPost, drivePath(draft)+"/drop", nil)
}

func (c *conn) ReopenDraft(ctx context.Context, draft string) error {
	return c.do(ctx, http.MethodPost, drivePath(draft)+"/reopen", nil)
}
