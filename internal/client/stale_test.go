package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestScanStaleThatTakesTooLong(t *testing.T) {
	scan, silent := longScan, silentFor
	longScan, silentFor = 100*time.Millisecond, 500*time.Millisecond
	defer func() { longScan, silentFor = scan, silent }()
	for _, tc := range []struct {
		name   string
		takes  time.Duration
		status int
		here   bool
	}{
		{"a proxy gives up on a long scan", 200 * time.Millisecond, http.StatusGatewayTimeout, true},
		{"a proxy says nothing at all", time.Second, http.StatusOK, true},
		{"a proxy finds no server", 0, http.StatusBadGateway, false},
	} {
		var asked atomic.Int32
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked.Add(1)
			time.Sleep(tc.takes)
			http.Error(w, "<h1>No answer</h1>", tc.status)
		}))
		d := &remote{c: dial(Config{URL: s.URL, Token: token, Patience: -1}), path: "/v1/drives/d"}
		ok, err := d.ScanStale(t.Context(), "", 0, false, false, &struct{}{})
		s.Close()
		if ok || (err == nil) != tc.here || asked.Load() != 1 {
			t.Errorf("%s: %v, %v after %d requests", tc.name, ok, err, asked.Load())
		}
		if err != nil {
			clear(t, err, api.CodeUnavailable, "answered 502")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	d := &remote{c: dial(Config{URL: "http://127.0.0.1:1", Token: token}), path: "/v1/drives/d"}
	if ok, err := d.ScanStale(ctx, "", 0, false, false, &struct{}{}); ok || err != context.Canceled {
		t.Fatal(ok, err)
	}
}
