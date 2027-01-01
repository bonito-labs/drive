package relayregistry

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/relaypool"
)

func TestLiveProvision(t *testing.T) {
	dir := directory(t)
	const host = "relay.example.com"
	bindErr := errors.New("bind failed")
	failed := func(relaypool.Tenant) error { return bindErr }
	remove := func(string) error { return nil }
	if _, err := Provision(dir, host, 7421, 7422, failed, remove); !errors.Is(err, bindErr) {
		t.Fatal(err)
	}
	if tenants, err := Load(dir); err != nil || len(tenants) != 0 {
		t.Fatal("failed bind was persisted")
	}
	var live relaypool.Tenant
	add := func(tenant relaypool.Tenant) error { live = tenant; return nil }
	code, err := Provision(dir, host, 7421, 7422, add, remove)
	if err != nil || live.Public != "relay.example.com:7421" {
		t.Fatal(err)
	}
	if err := Revoke(dir, 7421, func(string) error { return bindErr }); !errors.Is(err, bindErr) {
		t.Fatal(err)
	}
	if request(dir, code).Code != 200 {
		t.Fatal("failed removal did not restore registration")
	}
	var removed string
	if err := Revoke(dir, 7421, func(addr string) error { removed = addr; return nil }); err != nil || removed != live.Public {
		t.Fatal(err)
	}
	if tenants, err := Load(dir); err != nil || len(tenants) != 0 {
		t.Fatal("removed registration still present")
	}
}

func TestLiveRollback(t *testing.T) {
	dir := directory(t)
	var removed string
	_, err := Provision(dir, "relay.example.com", 7421, 7422, func(relaypool.Tenant) error {
		// A directory appearing at the destination makes the registry write fail.
		if err := os.Mkdir(filepath.Join(dir, filename), 0700); err != nil {
			t.Fatal(err)
		}
		return nil
	}, func(addr string) error { removed = addr; return nil })
	if err == nil || removed != "relay.example.com:7421" {
		t.Fatal("failed persistence did not release the listener")
	}
}

func TestSignup(t *testing.T) {
	dir := directory(t)
	const host = "relay.example.com"
	if _, err := Add(dir, host, 7420, 7421); err != nil {
		t.Fatal(err)
	}
	activated := map[string]relaypool.Tenant{}
	h := Signup(dir, host, "test-pin", 7421, 3, func(tenant relaypool.Tenant) error { activated[tenant.Public] = tenant; return nil }, func(string) error { return nil })
	var wg sync.WaitGroup
	replies := make(chan *httptest.ResponseRecorder, 12)
	for i := range cap(replies) {
		wg.Go(func() {
			w := httptest.NewRecorder()
			r := httptest.NewRequest("POST", "/v1/signup", nil)
			r.RemoteAddr = fmt.Sprintf("192.0.2.%d:123", i+1)
			h.ServeHTTP(w, r)
			replies <- w
		})
	}
	wg.Wait()
	close(replies)
	success := 0
	for w := range replies {
		if w.Code == http.StatusServiceUnavailable {
			continue
		}
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected response %d", w.Code)
		}
		var cfg map[string]string
		if json.Unmarshal(w.Body.Bytes(), &cfg) != nil || len(cfg) != 4 || cfg["pin"] != "test-pin" {
			t.Fatal("bad config")
		}
		tenant, ok := activated[cfg["public"]]
		if !ok || cfg["control"] != tenant.Control || cfg["token"] != tenant.Token {
			t.Fatal("wrong tenant")
		}
		success++
	}
	tenants, err := Load(dir)
	if err != nil || len(tenants) != 3 || len(activated) != 2 || success != 2 || activated["relay.example.com:7423"].Token == activated["relay.example.com:7425"].Token {
		t.Fatal("incorrect signup allocation")
	}
}

func TestSignupRate(t *testing.T) {
	now := time.Now()
	var l signupLimiter
	for i := range 30 {
		if !l.allow(fmt.Sprintf("192.0.2.%d:1", i), now) {
			t.Fatal("premature global limit")
		}
	}
	if l.allow("127.0.0.1:9", now) || !l.allow("127.0.0.1:9", now.Add(time.Minute)) {
		t.Fatal("global limit or expiry")
	}
	for i := range 4 {
		if l.allow(fmt.Sprintf("[2001:db8::%d]:9", i), now.Add(time.Minute)) != (i < 3) {
			t.Fatal("IPv6 prefix limit")
		}
	}
	h := Signup(directory(t), "relay.example.com", "pin", 65535, 1, nil, nil)
	for i := range 4 {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/v1/signup", nil)
		r.Header.Set("X-Forwarded-For", fmt.Sprintf("192.0.2.%d", i))
		h.ServeHTTP(w, r)
		if i == 3 && (w.Code != 429 || w.Header().Get("Retry-After") != "60") {
			t.Fatal("missing peer limit")
		}
		if i < 3 && w.Code != 503 {
			t.Fatal("invalid configuration accepted")
		}
	}
}

func TestSignupSlidingWindow(t *testing.T) {
	var l signupLimiter
	now := time.Now()
	for i := range 3 {
		if !l.allow("192.0.2.1:123", now.Add(time.Duration(i)*time.Second)) {
			t.Fatal("premature peer limit")
		}
	}
	if l.allow("[::ffff:192.0.2.1]:456", now.Add(time.Minute-time.Nanosecond)) {
		t.Fatal("mapped IPv4 peer received a separate limit")
	}
	if !l.allow("192.0.2.1:789", now.Add(time.Minute)) || l.allow("192.0.2.1:123", now.Add(time.Minute)) {
		t.Fatal("expected exactly one attempt to expire")
	}
}

func TestSignupSkipsBusyPort(t *testing.T) {
	dir := directory(t)
	tenant, err := allocate(dir, "relay.example.com", 17000, 2, func(t relaypool.Tenant) error {
		if t.Public == "relay.example.com:17000" {
			return syscall.EADDRINUSE
		}
		return nil
	}, func(string) error { return nil })
	if err != nil || tenant.Public != "relay.example.com:17002" {
		t.Fatal("expected next available port pair", err)
	}
}

func TestSignupSkipsListenConflict(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	tenant, err := allocate(directory(t), "relay.example.com", 65532, 2, func(tenant relaypool.Tenant) error {
		if tenant.Public == "relay.example.com:65532" {
			second, err := net.Listen("tcp4", ln.Addr().String())
			if err == nil {
				second.Close()
				t.Fatal("duplicate bind succeeded")
			}
			return err
		}
		return nil
	}, func(string) error { return nil })
	if err != nil || tenant.Control != "relay.example.com:65535" {
		t.Fatal("did not skip busy pair", err)
	}
}

func TestSignupStopsOnRollbackFailure(t *testing.T) {
	dir := directory(t)
	path := filepath.Join(dir, filename)
	calls := 0
	_, err := allocate(dir, "relay.example.com", 17000, 2, func(relaypool.Tenant) error {
		calls++
		return os.Mkdir(path, 0700)
	}, func(string) error {
		return syscall.EADDRINUSE
	})
	if calls != 1 || !errors.Is(err, syscall.EADDRINUSE) || !errors.As(err, new(*os.LinkError)) {
		t.Fatalf("activation calls = %d, error = %v", calls, err)
	}
}
