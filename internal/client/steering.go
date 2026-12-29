package client

import (
	"context"
	"net/http"

	"github.com/bonito-labs/drive/internal/api"
)

var _ api.Steering = (*remote)(nil)
var _ api.SteeringStarter = (*remote)(nil)

func (d *remote) SteeringNews(ctx context.Context) (api.SteeringNews, error) {
	return fetch[api.SteeringNews](ctx, d.c, get(d.path+"/steering", nil))
}

func (d *remote) SawSteering(ctx context.Context, seq int64) error {
	return d.c.do(ctx, http.MethodPut, d.path+"/steering", map[string]int64{"seq": seq})
}

func (d *remote) StartSteering(ctx context.Context, seq int64) error {
	return d.c.do(ctx, http.MethodPut, d.path+"/steering/start", map[string]int64{"seq": seq})
}
