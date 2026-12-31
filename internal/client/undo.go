package client

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// longPlan is when a plan has taken too long for the connection to be at fault
// alone. It is less than the minute in which many proxies want an answer.
var longPlan = 10 * time.Second

// PlanUndo has the server plan an undo, which changes nothing. It returns false
// if the caller should plan it with the smaller requests that any server takes.
func (d *remote) PlanUndo(ctx context.Context, ask, answer any) (bool, error) {
	req, err := send(http.MethodPost, d.path+"/undo", ask)
	if err != nil {
		return false, nil // a year that RFC 3339 does not have
	}
	req.repeatable, req.dry = true, true
	start := time.Now()
	err = d.c.roundTrip(ctx, req, answer)
	var refusal *api.Error
	if err == nil || !errors.As(err, &refusal) {
		return err == nil, err
	}
	switch {
	case refusal.Code == api.CodeInvalid || refusal.Code == api.CodeTooLarge:
		// The server does not know this request, or the selection is wrong.
		// Planning here says so in the second case.
		return false, nil
	case refusal.Code == api.CodeNotFound && strings.HasPrefix(refusal.Message, "This server has no such address."):
		return false, nil
	case refusal.NoAnswer && time.Since(start) > max(d.c.patience, longPlan):
		// A proxy can end one long request where many short ones get through.
		return false, nil
	}
	return false, err
}
