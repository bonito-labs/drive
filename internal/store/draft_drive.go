package store

import (
	"context"

	"github.com/bonito-labs/drive/internal/api"
)

// ReviewDraft and AskDraft use the account and id that opened this drive.
func (d *Drive) ReviewDraft(ctx context.Context) (api.DraftReview, error) {
	return d.by.ReviewDraft(ctx, d.id)
}

func (d *Drive) AskDraft(ctx context.Context, req api.AskRequest) error {
	return d.by.AskDraft(ctx, d.id, req)
}
