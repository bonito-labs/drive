package client

import (
	"context"
	"net/http"

	"github.com/bonito-labs/drive/internal/api"
)

var _ api.Links = (*remote)(nil)

func (d *remote) CreateLink(ctx context.Context, req api.LinkRequest) (api.Link, error) {
	return post[api.Link](ctx, d.c, d.path+"/links", req, false)
}

func (d *remote) Links(ctx context.Context) ([]api.Link, error) {
	out, err := fetch[struct {
		Links []api.Link `json:"links"`
	}](ctx, d.c, get(d.path+"/links", nil))
	return out.Links, err
}

func (d *remote) RevokeLink(ctx context.Context, id string) error {
	return d.c.do(ctx, http.MethodDelete, d.path+"/links/"+seg(id), nil)
}
