package client

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// longScan is when a scan has taken too long for the connection to be at fault
// alone. It is less than the minute in which many proxies want an answer.
var longScan = 10 * time.Second

// ScanStale has the server find the outputs whose inputs changed since. It
// returns false if the caller should do so with the smaller requests that any
// server takes.
func (d *remote) ScanStale(ctx context.Context, folder string, limit int, all, coverage bool, reply any) (bool, error) {
	start := time.Now()
	err := d.c.roundTrip(ctx, get(d.path+"/stale", values("folder", folder, "limit", limit, "all", all, "coverage", coverage)), reply)
	var refusal *api.Error
	if err == nil || !errors.As(err, &refusal) {
		return err == nil, err
	}
	switch {
	case refusal.Code == api.CodeInvalid || refusal.Code == api.CodeTooLarge:
		return false, nil
	case refusal.Code == api.CodeNotFound && strings.HasPrefix(refusal.Message, "This server has no such address."):
		return false, nil
	case refusal.NoAnswer && time.Since(start) > max(d.c.patience, longScan):
		// A proxy can end one long request where many short ones get through.
		return false, nil
	}
	return false, err
}
