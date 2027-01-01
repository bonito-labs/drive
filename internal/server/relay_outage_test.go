package server

import (
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRelayInvalidConfigDoesNotStartRetrying(t *testing.T) {
	s, local, _ := listening(t, t.TempDir(), Listen{Relay: &RelayConfig{}})
	if _, err := s.Share(t.Context(), true); err == nil || !strings.Contains(err.Error(), "invalid relay address") {
		t.Fatalf("expected malformed configuration error, got %v", err)
	}
	if s.Shared() || s.RelayPending() || s.RelayConnected() || s.Place().URL != local {
		t.Fatal("malformed relay configuration enabled sharing")
	}
}

func TestRelayShareOffStopsDespiteRestartError(t *testing.T) {
	// A listening socket stalls the initial TLS handshake until share off.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	cfg := &RelayConfig{
		Public: "relay.example.com:7421", Control: l.Addr().String(),
		Pin: strings.Repeat("a", 52), Token: rand.Text(),
	}
	s, local, _ := listening(t, t.TempDir(), Listen{Relay: cfg})
	if _, err := s.Share(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if !s.RelayPending() || s.RelayConnected() {
		t.Fatal("expected a pending registration")
	}
	// A nonempty directory cannot be removed as a restart configuration.
	if err := os.MkdirAll(filepath.Join(s.relayRestartPath(), "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Share(t.Context(), false); err == nil {
		t.Fatal("share off ignored restart configuration error")
	}
	if s.Shared() || s.RelayPending() || s.RelayConnected() || s.Place().URL != local {
		t.Fatal("restart configuration error prevented share off")
	}
}
