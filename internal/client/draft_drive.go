package client

import (
	"context"
	"net/http"

	"github.com/bonito-labs/drive/internal/api"
)

// The path is the id returned by Open, even when the caller used a name.
func (d *remote) ReviewDraft(ctx context.Context) (api.DraftReview, error) {
	return fetch[api.DraftReview](ctx, d.c, get(d.path+"/review", nil))
}

func (d *remote) AskDraft(ctx context.Context, req api.AskRequest) error {
	return d.c.do(ctx, http.MethodPost, d.path+"/ask", req)
}
