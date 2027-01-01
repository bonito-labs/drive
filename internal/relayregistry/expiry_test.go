package relayregistry

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/relaypool"
)

func signupForExpiry(t *testing.T, dir string, first int) relaypool.Tenant {
	t.Helper()
	tenant, err := allocate(dir, "relay.example.com", first, 1, func(relaypool.Tenant) error { return nil }, func(string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	return tenant
}

func storedRecords(t *testing.T, dir string) []record {
	t.Helper()
	regs, err := read(dir)
	if err != nil {
		t.Fatal(err)
	}
	return regs
}

func TestExpiryProtectsExistingDrives(t *testing.T) {
	dir := directory(t)
	legacy := record{Host: "relay.example.com", PublicPort: 8000, ControlPort: 8001, Token: rand.Text()}
	if err := save(dir, []record{legacy}); err != nil {
		t.Fatal(err)
	}
	pending, err := Add(dir, "relay.example.com", 8002, 8003)
	if err != nil {
		t.Fatal(err)
	}
	spent, err := Add(dir, "relay.example.com", 8004, 8005)
	if err != nil {
		t.Fatal(err)
	}
	if request(dir, spent).Code != http.StatusOK {
		t.Fatal("could not redeem invite")
	}

	used := signupForExpiry(t, dir, 8006)
	abandoned := signupForExpiry(t, dir, 8008)
	records := storedRecords(t, dir)
	for _, r := range records[:3] {
		if !r.SignedUpAt.IsZero() {
			t.Fatal("legacy or operator assignment given a signup deadline")
		}
	}
	for _, r := range records[3:] {
		if r.SignedUpAt.IsZero() || !r.FirstActiveAt.IsZero() {
			t.Fatal("new signup missing creation time or marked active early")
		}
	}
	if err := MarkActive(t.Context(), dir, used.Token); err != nil {
		t.Fatal(err)
	}
	first := storedRecords(t, dir)[3].FirstActiveAt
	if first.IsZero() {
		t.Fatal("first host registration not persisted")
	}
	if err := MarkActive(t.Context(), dir, used.Token); err != nil {
		t.Fatal(err)
	}
	if !storedRecords(t, dir)[3].FirstActiveAt.Equal(first) {
		t.Fatal("subsequent registration replaced the first timestamp")
	}

	// Resume solely from the on-disk registry, with no live sessions.
	restarted := directory(t)
	if err := save(restarted, storedRecords(t, dir)); err != nil {
		t.Fatal(err)
	}
	at := records[4].SignedUpAt.Add(time.Hour)
	for _, ttl := range []time.Duration{0, -time.Hour} {
		if _, err := Reap(restarted, at, ttl, nil, nil); err == nil {
			t.Fatal("accepted nonpositive lifetime")
		}
	}
	if n, err := Reap(restarted, at.Add(-time.Nanosecond), time.Hour, nil, nil); err != nil || n != 0 {
		t.Fatal("expired too soon", n, err)
	}
	if n, err := Reap(restarted, at, time.Hour, nil, nil); err != nil || n != 1 {
		t.Fatal("failed to expire on the deadline", n, err)
	}
	if n, err := Reap(restarted, at.AddDate(10, 0, 0), time.Hour, nil, nil); err != nil || n != 0 {
		t.Fatal("removed retained registrations", n, err)
	}
	if left := storedRecords(t, restarted); len(left) != 4 || left[0] != legacy || left[3].Token != used.Token {
		t.Fatal("wrong records retained")
	}
	if request(restarted, pending).Code != http.StatusOK {
		t.Fatal("operator invite stopped working")
	}
	replacement := signupForExpiry(t, restarted, 8008)
	if replacement.Public != abandoned.Public || replacement.Token == abandoned.Token {
		t.Fatal("did not safely reuse the expired port")
	}
	if err := MarkActive(t.Context(), restarted, abandoned.Token); err == nil || strings.Contains(err.Error(), abandoned.Token) {
		t.Fatal("stale token accepted or exposed")
	}
	if n, err := Reap(restarted, time.Now().Add(2*time.Hour), time.Hour, nil, nil); err != nil || n != 1 {
		t.Fatal("stale registration activated replacement", n, err)
	}
}

func TestExpiryWaitsForAWorkingListener(t *testing.T) {
	dir := directory(t)
	tenant := signupForExpiry(t, dir, 12100)
	now := time.Now().Add(48 * time.Hour)
	var began time.Time
	since := func(addr string) time.Time {
		if addr != tenant.Public {
			t.Fatalf("wrong listener: %s", addr)
		}
		return began
	}
	reap := func(want int) {
		t.Helper()
		if got, err := Reap(dir, now, 24*time.Hour, since, nil); err != nil || got != want {
			t.Fatalf("expired %d, %v; want %d", got, err, want)
		}
	}
	reap(0) // port still occupied
	began = now
	reap(0) // just recovered
	now = now.Add(29 * time.Second)
	reap(0)
	now = now.Add(time.Second)
	reap(1)
}

func TestExpiryRollback(t *testing.T) {
	dir := directory(t)
	first := signupForExpiry(t, dir, 8100)
	second := signupForExpiry(t, dir, 8102)
	busy := errors.New("remove failed")
	calls := []string{}
	at := time.Now().Add(2 * time.Hour)
	n, err := Reap(dir, at, time.Hour, nil, func(addr string) error {
		calls = append(calls, addr)
		if addr == first.Public {
			return busy
		}
		return nil
	})
	if n != 1 || !errors.Is(err, busy) || !slices.Equal(calls, []string{first.Public, second.Public}) {
		t.Fatalf("partial failure: %d %v %v", n, err, calls)
	}
	left, err := Load(dir)
	if err != nil || len(left) != 1 || left[0] != first {
		t.Fatal("failed removal did not restore just the failed record", err)
	}
	if n, err := Reap(dir, at, time.Hour, nil, func(addr string) error {
		if addr != first.Public {
			t.Fatal("retried a completed removal")
		}
		return nil
	}); n != 1 || err != nil {
		t.Fatal("retry failed", n, err)
	}
	if left, err := Load(dir); err != nil || len(left) != 0 {
		t.Fatal("expected valid empty registry", err)
	}
}

func TestExpiryCancelsConcurrentRegistration(t *testing.T) {
	dir := directory(t)
	tenant := signupForExpiry(t, dir, 8200)
	n, err := Reap(dir, time.Now().Add(2*time.Hour), time.Hour, nil, func(string) error {
		// Like live.Remove, cancel a listener and wait for its running
		// registration callback while the registry lock is still held.
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- MarkActive(ctx, dir, tenant.Token) }()
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				return errors.New("registration ignored listener cancellation")
			}
		case <-time.After(2 * time.Second):
			return errors.New("deadlock waiting for listener shutdown")
		}
		return nil
	})
	if n != 1 || err != nil {
		t.Fatal(n, err)
	}
}

func TestExpiryRacesFirstRegistration(t *testing.T) {
	dir := directory(t)
	for range 12 {
		tenant := signupForExpiry(t, dir, 8300)
		start := make(chan struct{})
		marked := make(chan error, 1)
		go func() { <-start; marked <- MarkActive(t.Context(), dir, tenant.Token) }()
		close(start)
		n, err := Reap(dir, time.Now().Add(2*time.Hour), time.Hour, nil, func(string) error { return nil })
		activeErr := <-marked
		if err != nil {
			t.Fatal(err)
		}
		left := storedRecords(t, dir)
		if activeErr == nil {
			if n != 0 || len(left) != 1 || left[0].FirstActiveAt.IsZero() {
				t.Fatal("removed a drive after accepting its registration")
			}
			if err := Remove(dir, 8300); err != nil {
				t.Fatal(err)
			}
		} else if n != 1 || len(left) != 0 {
			t.Fatal("registration and expiry both failed", activeErr)
		}
	}
}
