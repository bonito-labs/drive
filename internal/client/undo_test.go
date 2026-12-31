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

func TestPlanUndoThatTakesTooLong(t *testing.T) {
	plan, silent := longPlan, silentFor
	longPlan, silentFor = 100*time.Millisecond, 500*time.Millisecond
	defer func() { longPlan, silentFor = plan, silent }()
	for _, tc := range []struct {
		name   string
		takes  time.Duration
		status int
		here   bool
	}{
		{"a proxy gives up on a long plan", 200 * time.Millisecond, http.StatusGatewayTimeout, true},
		{"a proxy says nothing at all", time.Second, http.StatusOK, true},
		{"a proxy finds no server", 0, http.StatusBadGateway, false},
	} {
		var asked atomic.Int32
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			asked.Add(1)
			time.Sleep(tc.takes)
			http.Error(w, "<h1>No answer</h1>", tc.status)
		}))
		c := dial(Config{URL: s.URL, Token: token, Patience: -1})
		ok, err := (&remote{c: c, path: "/v1/drives/d"}).PlanUndo(t.Context(), struct{}{}, &struct{}{})
		s.Close()
		if ok || (err == nil) != tc.here || asked.Load() != 1 {
			t.Errorf("%s: %v, %v after %d requests", tc.name, ok, err, asked.Load())
		}
		if err != nil {
			clear(t, err, api.CodeUnavailable, "answered 502")
		}
	}
}

func TestPlanUndoSaysNothingOfSaving(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	defer s.Close()
	d := &remote{c: dial(Config{URL: s.URL, Token: token, Patience: -1}), path: "/v1/drives/d"}
	ok, err := d.PlanUndo(t.Context(), struct{}{}, &struct{}{})
	if ok {
		t.Fatal("a plan out of nothing")
	}
	clear(t, err, api.CodeUnavailable, "Cannot reach the Bonito server")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if ok, err := d.PlanUndo(ctx, struct{}{}, &struct{}{}); ok || err != context.Canceled {
		t.Fatal(ok, err)
	}
}
