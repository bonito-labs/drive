//go:build unix

package harness

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRestartTimeout(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		listen     bool
	}{
		{"not listening", "no connection", false},
		{"listening but stalled", "connected but received no HTTP response", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := fake(t, "ok")
			opt.Env = append(opt.Env, "GOMAXPROCS=2")
			s, err := Start(t.Context(), opt)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			})
			if err := s.Stop(); err != nil {
				t.Fatal(err)
			}
			if tc.listen {
				// A listener can accept TCP while startup is still preparing HTTP.
				l, err := net.Listen("tcp", s.addr)
				if err != nil {
					t.Fatal(err)
				}
				defer l.Close()
			}
			s.home.Setenv("HARNESS_SERVER", "hang")
			s.opt.Ready = 2 * time.Second
			err = s.Restart(t.Context())
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "starting slowly") || !strings.Contains(err.Error(), "goroutine ") || strings.Contains(err.Error(), "stopped cleanly") {
				t.Fatalf("expected only this attempt and %q, got %v", tc.want, err)
			}
			if alive(s.PID()) || !strings.Contains(s.Logs(), "stopped cleanly") {
				t.Fatal("the server survived or its earlier log was lost")
			}
		})
	}
}

func TestCanceledProbeCannotReportReady(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer other.Close()
	opt := fake(t, "hang")
	opt.Env = append(opt.Env, "GOMAXPROCS=2")
	opt.Addr = other.Listener.Addr().String()
	opt.Data = t.TempDir()
	s, err := Start(ctx, opt)
	if s != nil {
		s.Close()
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation during the probe, got %v", err)
	}
}
