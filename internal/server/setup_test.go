package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/store"
)

const (
	setupURL  = "https://drive.example.com"
	setupCode = "b9VLJqwvPeU9z6vrRrJXD0rUBwiNQVRw"
)

func setupSite(t *testing.T, dir, code string) *Server {
	t.Helper()
	s, err := New(Config{Data: dir, Name: "Research", SetupCode: code})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	s.SetPlace(Place{URL: setupURL})
	return s
}

func setupRequest(s *Server, address, origin, code string) *httptest.ResponseRecorder {
	method := "GET"
	if code != "" {
		method = "POST"
	}
	req := httptest.NewRequest(method, address+"/v1/setup", strings.NewReader(`{"code":"`+code+`"}`))
	req.Header.Set("Bonito-Console", "1")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

func checkSetup(t *testing.T, s *Server, want string) {
	t.Helper()
	w := setupRequest(s, setupURL, "", "")
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"available":`+want+`}` || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("setup status %d %s", w.Code, w.Body.String())
	}
}

func TestBrowserSetupOnce(t *testing.T) {
	dir := t.TempDir()
	s := setupSite(t, dir, setupCode)
	checkSetup(t, s, "false")
	owner, err := s.SetupOwner(t.Context(), "Owner", "server")
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Account(owner.Secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateDrive(t.Context(), "Research"); err != nil {
		t.Fatal(err)
	}
	checkSetup(t, s, "true")
	for _, trial := range []struct {
		address, origin, code string
		status                int
	}{
		{setupURL, "https://other.example.com", setupCode, 403},
		{setupURL, "", setupCode, 403},
		{"http://drive.example.com", "http://drive.example.com", setupCode, 409},
		{"https://127.0.0.1", "https://127.0.0.1", setupCode, 409},
		{setupURL, setupURL, "incorrect", 401},
	} {
		w := setupRequest(s, trial.address, trial.origin, trial.code)
		if w.Code != trial.status || strings.Contains(w.Body.String(), trial.code) || w.Header().Get("Set-Cookie") != "" {
			t.Errorf("expected %d without a code or cookie, got %d", trial.status, w.Code)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = setupSite(t, dir, "")
	checkSetup(t, s, "false")
	s.Close()
	s = setupSite(t, dir, setupCode)
	checkSetup(t, s, "true")
	answers := make(chan *httptest.ResponseRecorder, 8)
	for range cap(answers) {
		go func() { answers <- setupRequest(s, setupURL, setupURL, setupCode) }()
	}
	var cookie *http.Cookie
	for range cap(answers) {
		w := <-answers
		if w.Code == 409 && w.Header().Get("Set-Cookie") == "" {
			continue
		}
		cookies := w.Result().Cookies()
		if cookie != nil || w.Code != 200 || len(cookies) != 1 || strings.TrimSpace(w.Body.String()) != `{"ok":true}` {
			t.Fatalf("unexpected claim response %d %s", w.Code, w.Body.String())
		}
		cookie = cookies[0]
	}
	if cookie == nil || !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.Name != sessionCookie || cookie.Value == setupCode {
		t.Fatal("expected exactly one secure owner session")
	}
	if _, err := s.Store.SessionAccount(cookie.Value, ""); err != nil {
		t.Fatal(err)
	}
	checkSetup(t, s, "false")
	s.Close()
	s = setupSite(t, dir, strings.Repeat("z", 32))
	checkSetup(t, s, "false")
	r := httptest.NewRequest("GET", setupURL+"/v1/me", nil)
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"admin":true`) || !strings.Contains(w.Body.String(), `"Owner"`) {
		t.Fatalf("owner session did not survive restart: %d %s", w.Code, w.Body.String())
	}
}

func TestBrowserSetupLostResponse(t *testing.T) {
	dir := t.TempDir()
	s := setupSite(t, dir, setupCode)
	if _, err := s.SetupOwner(t.Context(), "Owner", "server"); err != nil {
		t.Fatal(err)
	}
	claim := func() string {
		w := setupRequest(s, setupURL, setupURL, setupCode)
		if w.Code != 200 {
			t.Fatalf("claim %d %s", w.Code, w.Body.String())
		}
		return w.Result().Cookies()[0].Value
	}
	lost := claim()
	s.Close()
	s, err := New(Config{Data: dir, SetupCode: setupCode, Now: func() time.Time { return time.Now().Add(time.Minute) }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetPlace(Place{URL: setupURL})
	checkSetup(t, s, "true")
	reissued := claim()
	if _, err := s.Store.SessionAccount(lost, ""); err == nil {
		t.Fatal("the replaced session still works")
	}
	if _, err := s.Store.SessionAccount(reissued, ""); err != nil {
		t.Fatal(err)
	}
	checkSetup(t, s, "false")
	if got := setupRequest(s, setupURL, setupURL, setupCode); got.Code != 409 {
		t.Fatal("a confirmed session reopened setup")
	}
}

func TestBrowserSetupRetryAfterConflict(t *testing.T) {
	var advance atomic.Int64
	s, err := New(Config{Data: t.TempDir(), SetupCode: setupCode, Now: func() time.Time {
		return time.Now().Add(time.Duration(advance.Load()))
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetPlace(Place{URL: setupURL})
	if _, err := s.SetupOwner(t.Context(), "Owner", "server"); err != nil {
		t.Fatal(err)
	}
	post := func(status int) *httptest.ResponseRecorder {
		t.Helper()
		w := setupRequest(s, setupURL, setupURL, setupCode)
		if w.Code != status {
			t.Fatalf("claim %d: %s, expected %d", w.Code, w.Body.String(), status)
		}
		return w
	}
	lost := post(200).Result().Cookies()[0]
	post(409)
	advance.Store(int64(31 * time.Second))
	retry := post(200).Result().Cookies()[0]
	if _, err := s.Store.SessionAccount(lost.Value, ""); err == nil {
		t.Fatal("old provisional cookie still usable")
	}
	if _, err := s.Store.SessionAccount(retry.Value, ""); err != nil {
		t.Fatal(err)
	}
	advance.Store(int64(time.Minute * 2))
	post(409)
}

func TestBrowserSetupEndsOnOtherDevice(t *testing.T) {
	for _, method := range []string{"link", "device"} {
		t.Run(method, func(t *testing.T) {
			s := setupSite(t, t.TempDir(), setupCode)
			ctx := t.Context()
			owner, err := s.SetupOwner(ctx, "Owner", "server")
			if err != nil {
				t.Fatal(err)
			}
			a, err := s.Store.Account(owner.Secret, "")
			if err != nil {
				t.Fatal(err)
			}
			claim := setupRequest(s, setupURL, setupURL, setupCode)
			if claim.Code != 200 {
				t.Fatal(claim.Code)
			}
			pending := claim.Result().Cookies()[0]
			if method == "link" {
				code, _, err := a.SignInLink(ctx, time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Store.RedeemLink(ctx, code, "laptop", ""); err != nil {
					t.Fatal(err)
				}
			} else {
				start, err := s.Store.StartDevice(ctx, "laptop", "127.0.0.1")
				if err != nil {
					t.Fatal(err)
				}
				if err := a.DecideDevice(ctx, start.UserCode, true); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Store.PollDevice(ctx, start.DeviceCode); err != nil {
					t.Fatal(err)
				}
			}
			checkSetup(t, s, "false")
			if _, err := s.Store.SessionAccount(pending.Value, ""); err == nil {
				t.Fatal("unconfirmed session survived another sign-in")
			}
		})
	}
}

func TestBrowserSetupRequiresOptInOnCreation(t *testing.T) {
	if s, err := New(Config{Data: t.TempDir(), SetupCode: "short"}); err == nil {
		s.Close()
		t.Fatal("accepted a short setup code")
	}
	dir := t.TempDir()
	s := setupSite(t, dir, "")
	if _, err := s.SetupOwner(t.Context(), "Owner", "desktop"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s = setupSite(t, dir, setupCode)
	checkSetup(t, s, "false")
	if _, err := s.SetupOwner(t.Context(), "Owner", "desktop"); err == nil {
		t.Fatal("reopened setup for existing owner")
	}
	if w := setupRequest(s, setupURL, setupURL, setupCode); w.Code != 409 {
		t.Fatalf("unexpected setup response %d", w.Code)
	}
}

func TestBrowserSetupRecovery(t *testing.T) {
	dir := t.TempDir()
	s := setupSite(t, dir, setupCode)
	owner, err := s.SetupOwner(t.Context(), "Owner", "server")
	if err != nil {
		t.Fatal(err)
	}
	checkSetup(t, s, "true")
	welcome := setupRequest(s, setupURL, setupURL, setupCode)
	if welcome.Code != 200 {
		t.Fatal(welcome.Code)
	}
	pending := welcome.Result().Cookies()[0]
	s.Close()
	restored := t.TempDir()
	if _, err := store.Restore(t.Context(), dir, restored, store.RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	fresh := setupSite(t, restored, setupCode)
	checkSetup(t, fresh, "false")
	if _, err := fresh.Store.SessionAccount(pending.Value, ""); err == nil {
		t.Fatal("an unconfirmed setup cookie survived restore")
	}
	s = setupSite(t, dir, setupCode)
	// A normal owner sign-in also consumes the first-browser permission.
	r := httptest.NewRequest("POST", setupURL+"/v1/session", strings.NewReader(`{"token":"`+owner.Secret+`"}`))
	r.Header.Set("Origin", setupURL)
	r.Header.Set("Bonito-Console", "1")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 204 {
		t.Fatalf("owner sign-in %d %s", w.Code, w.Body.String())
	}
	checkSetup(t, s, "false")
	if _, err := s.Store.SessionAccount(pending.Value, ""); err == nil {
		t.Fatal("an unconfirmed setup cookie survived token sign-in")
	}
}
