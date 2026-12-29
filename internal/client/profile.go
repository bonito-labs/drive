package client

import (
	"context"
	"net/http"

	"github.com/bonito-labs/drive/internal/api"
)

var _ api.Profile = (*conn)(nil)

func (c *conn) RenameMe(ctx context.Context, change api.NameChange) (api.User, error) {
	req, err := send(http.MethodPatch, "/v1/me", change)
	if err != nil {
		return api.User{}, err
	}
	return fetch[api.User](ctx, c, req)
}
