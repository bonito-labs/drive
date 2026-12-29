package store

import (
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// timed is a store whose clock a test moves, with an owner signed in.
func timed(t *testing.T) (*Store, *Account, func(time.Duration)) {
	var ahead atomic.Int64
	s, err := Open(t.TempDir(), Options{
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	owner, err := s.Setup(t.Context(), "Boss", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Account(owner.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	return s, a, func(d time.Duration) { ahead.Add(int64(d)) }
}

func count(t *testing.T, s *Store, table string) (n int) {
	t.Helper()
	if err := s.read(bg, func(q *conn) error {
		_, err := q.get(`SELECT COUNT(*) FROM `+table, nil, &n)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func browser(t *testing.T, s *Store, a *Account) (cookie, token string) {
	t.Helper()
	made, err := a.CreateToken(t.Context(), api.TokenRequest{Label: "Browser", Kind: api.DeviceToken})
	if err != nil {
		t.Fatal(err)
	}
	cookie, err = s.NewSession(t.Context(), made.Info.ID)
	if err != nil {
		t.Fatal(err)
	}
	return cookie, made.Info.ID
}

func TestSessionsSlideAndEnd(t *testing.T) {
	s, boss, pass := timed(t)
	cookie, token := browser(t, s, boss)
	expires := func() (at int64) {
		s.read(bg, func(q *conn) error {
			_, err := q.get(`SELECT expires FROM sessions WHERE token = ?`, []any{token}, &at)
			return err
		})
		return at
	}
	use := func() error {
		_, err := s.SessionAccount(cookie, "")
		return err
	}

	first := expires()
	pass(30 * time.Minute)
	if err := use(); err != nil || expires() != first {
		t.Fatal("extended within the hour:", err)
	}
	for range 3 {
		pass(29 * 24 * time.Hour)
		if err := use(); err != nil {
			t.Fatal("in use, so it lasts:", err)
		}
	}
	pass(30*24*time.Hour + time.Second)
	if err := use(); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatal("unused for 30 days:", err)
	}
	// The next sign-in clears away what expired, and its token.
	browser(t, s, boss)
	if n := count(t, s, "sessions"); n != 1 {
		t.Error("sessions:", n)
	}
	if n := count(t, s, "tokens"); n != 2 {
		t.Error("tokens:", n)
	}

	cookie, token = browser(t, s, boss)
	if _, err := boss.RevokeToken(t.Context(), token); err != nil {
		t.Fatal(err)
	}
	if err := use(); err == nil || count(t, s, "sessions") != 1 {
		t.Error("a revoked token keeps its session:", err)
	}
}

func TestLinkTimes(t *testing.T) {
	s, boss, pass := timed(t)
	for ttl, want := range map[time.Duration]time.Duration{0: 5 * time.Minute, time.Hour: time.Hour, 1000 * time.Hour: 24 * time.Hour} {
		code, expires, err := boss.SignInLink(t.Context(), ttl)
		if got := expires.Sub(s.now()); err != nil || got > want || got < want-time.Second {
			t.Error(ttl, got, err)
		}
		pass(want)
		if _, err := s.RedeemLink(t.Context(), code, "x", ""); api.CodeOf(err) != api.CodeNotFound {
			t.Error("expired link:", ttl, err)
		}
	}

	// A label that is refused does not spend the link.
	code, _, _ := boss.SignInLink(t.Context(), 0)
	if _, err := s.RedeemLink(t.Context(), code, "", ""); api.CodeOf(err) != api.CodeInvalid {
		t.Fatal(err)
	}
	if _, err := s.RedeemLink(t.Context(), code, "phone", ""); err != nil {
		t.Fatal(err)
	}

	// A link ends with the access that made it.
	code, _, _ = boss.SignInLink(t.Context(), 0)
	if _, err := boss.RevokeToken(t.Context(), boss.token); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RedeemLink(t.Context(), code, "phone", ""); api.CodeOf(err) != api.CodeNotFound {
		t.Error("link of a revoked token:", err)
	}
}

func TestShortLivedAccessStaysShortLived(t *testing.T) {
	s, boss, _ := timed(t)
	me, _ := boss.Me(t.Context())
	short, err := s.Issue(t.Context(), me.User.ID, api.TokenRequest{Label: "borrowed", Kind: api.DeviceToken, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Account(short.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	code, _, err := a.SignInLink(t.Context(), 0)
	if err != nil {
		t.Fatal(err)
	}
	linked, err := s.RedeemLink(t.Context(), code, "phone", "")
	if err != nil {
		t.Fatal(err)
	}
	start, _ := s.StartDevice(t.Context(), "desk", "1")
	if err := a.DecideDevice(t.Context(), start.UserCode, true); err != nil {
		t.Fatal(err)
	}
	polled, err := s.PollDevice(t.Context(), start.DeviceCode)
	if err != nil {
		t.Fatal(err)
	}
	for _, made := range []api.NewToken{linked, polled} {
		if made.Info.Expires == nil || made.Info.Expires.After(*short.Info.Expires) {
			t.Error("outlives the access that let it in:", made.Info.Expires)
		}
	}
}

func TestDevices(t *testing.T) {
	s, boss, pass := timed(t)
	ctx := t.Context()
	start := func(address string) (api.DeviceStart, error) { return s.StartDevice(ctx, "desk", address) }

	first, err := start("a")
	if err != nil {
		t.Fatal(err)
	}
	if len(first.UserCode) != 9 || first.UserCode[4] != '-' || strings.Trim(first.UserCode, userCodeChars+"-") != "" {
		t.Fatal("user code:", first.UserCode)
	}
	typed := strings.ToLower(strings.ReplaceAll(first.UserCode, "-", ""))
	if d, err := boss.Device(ctx, typed); err != nil || d.Label != "desk" || d.Address != "a" {
		t.Fatal(d, err)
	}
	for range 4 {
		start("a")
	}
	if _, err := start("a"); api.CodeOf(err) != api.CodeRateLimited {
		t.Error("sixth from one address:", err)
	}
	for _, address := range []string{"b", "c", "d"} {
		for range 5 {
			if _, err := start(address); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := start("e"); api.CodeOf(err) != api.CodeRateLimited {
		t.Error("twenty-first:", err)
	}

	if _, err := s.PollDevice(ctx, first.DeviceCode); api.CodeOf(err) != api.CodeUnavailable {
		t.Error("waiting:", err)
	}
	if err := boss.DecideDevice(ctx, first.UserCode, true); err != nil {
		t.Fatal(err)
	}
	if err := boss.DecideDevice(ctx, first.UserCode, false); api.CodeOf(err) != api.CodeNotFound {
		t.Error("decided twice:", err)
	}
	tokens := count(t, s, "tokens")
	if made, err := s.PollDevice(ctx, first.DeviceCode); err != nil || made.Info.Label != "desk" || count(t, s, "tokens") != tokens+1 {
		t.Fatal(made, err)
	}
	if _, err := s.PollDevice(ctx, first.DeviceCode); api.CodeOf(err) != api.CodeNotFound {
		t.Error("handed over twice:", err)
	}

	pass(deviceTime)
	late, err := start("a")
	if err != nil {
		t.Fatal("expired requests still count:", err)
	}
	pass(deviceTime)
	if _, err := s.PollDevice(ctx, late.DeviceCode); api.CodeOf(err) != api.CodeNotFound {
		t.Error("expired:", err)
	}
	if err := boss.DecideDevice(ctx, late.UserCode, true); api.CodeOf(err) != api.CodeNotFound {
		t.Error("approving an expired request:", err)
	}

	pass(deviceTime)
	real, _ := start("a")
	for i := range maxGuesses {
		if _, err := boss.Device(ctx, "BBBB-BBBB"); api.CodeOf(err) != api.CodeNotFound {
			t.Fatal("guess", i, err)
		}
	}
	if _, err := boss.Device(ctx, real.UserCode); api.CodeOf(err) != api.CodeRateLimited {
		t.Error("after ten wrong codes:", err)
	}
	pass(deviceTime)
	real, _ = start("a")
	if _, err := boss.Device(ctx, real.UserCode); err != nil {
		t.Error("ten minutes later:", err)
	}
}
