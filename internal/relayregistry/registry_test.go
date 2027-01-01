package relayregistry

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bonito-labs/drive/internal/privatefile"
)

func directory(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "registry")
	if err := privatefile.Mkdir(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func request(dir, code string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/relay", nil)
	r.Header.Set("Authorization", "Bearer "+code)
	Handler(dir, "relay-pin").ServeHTTP(w, r)
	return w
}

func TestRedeemOnce(t *testing.T) {
	dir := directory(t)
	code, err := Add(dir, "relay.example.com", 7421, 7422)
	if err != nil {
		t.Fatal(err)
	}
	other, err := Add(dir, "::1", 7423, 7424)
	if err != nil {
		t.Fatal(err)
	}
	if code == other {
		t.Fatal("reused code")
	}
	path := filepath.Join(dir, filename)
	if err := privatefile.CheckFile(path); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || bytes.Contains(raw, []byte(code)) {
		t.Fatal("activation code stored in plaintext or registry unreadable")
	}
	if request(dir, rand.Text()).Code != http.StatusUnauthorized {
		t.Fatal("accepted unrelated code")
	}
	tenants, err := Load(dir)
	if err != nil || len(tenants) != 2 || tenants[0].Token == tenants[1].Token || tenants[1].Control != "[::1]:7424" {
		t.Fatal("invalid tenants")
	}
	var wg sync.WaitGroup
	responses := make(chan *httptest.ResponseRecorder, 16)
	for range cap(responses) {
		wg.Go(func() { responses <- request(dir, code) })
	}
	wg.Wait()
	close(responses)
	success := 0
	for w := range responses {
		if w.Code == http.StatusUnauthorized {
			continue
		}
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected status or cache policy: %d", w.Code)
		}
		success++
		var config map[string]string
		if json.Unmarshal(w.Body.Bytes(), &config) != nil || len(config) != 4 || config["public"] != "relay.example.com:7421" || config["control"] != "relay.example.com:7422" || config["token"] != tenants[0].Token || config["pin"] != "relay-pin" {
			t.Fatal("incorrect relay configuration")
		}
	}
	if success != 1 || request(dir, code).Code != http.StatusUnauthorized {
		t.Fatalf("%d successful redemptions or replay accepted", success)
	}
	if request(dir, other).Code != http.StatusOK {
		t.Fatal("other code consumed")
	}
}

func TestReserveAndRevoke(t *testing.T) {
	dir := directory(t)
	const host = "relay.example.com"
	code, err := Add(dir, host, 7421, 7422)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range [][2]int{{7422, 7423}, {7424, 7421}, {10, 10}, {0, 1}, {1, 65536}} {
		if _, err := Add(dir, host, p[0], p[1]); err == nil {
			t.Errorf("accepted ports %v", p)
		}
	}
	if Remove(dir, 7422) == nil {
		t.Fatal("removed by control port")
	}
	if err := Remove(dir, 7421); err != nil {
		t.Fatal(err)
	}
	if tenants, err := Load(dir); err != nil || len(tenants) != 0 {
		t.Fatal("tenant still present or registry invalid")
	}
	replacement, err := Add(dir, host, 7421, 7422)
	if err != nil {
		t.Fatal(err)
	}
	if request(dir, code).Code != http.StatusUnauthorized || request(dir, replacement).Code != http.StatusOK {
		t.Fatal("stale activation or replacement failed")
	}
}

func TestRejectInvalidStoredRegistration(t *testing.T) {
	dir := directory(t)
	code := rand.Text()
	first := record{Host: "relay.example.com", PublicPort: 7421, ControlPort: 7422, Token: rand.Text(), Activation: sha256.Sum256([]byte(code))}
	second := record{Host: "relay.example.com", PublicPort: 7423, ControlPort: 7424, Token: rand.Text(), Activation: first.Activation}
	if err := save(dir, []record{first, second}); err != nil {
		t.Fatal(err)
	}
	if request(dir, code).Code != http.StatusServiceUnavailable {
		t.Fatal("duplicate activation code could be redeemed twice")
	}
	for _, token := range []string{rand.Text() + "\n", strings.Repeat("x", 1025)} {
		first.Token = token
		if err := save(dir, []record{first}); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(dir); err == nil {
			t.Fatal("loaded a token the live relay rejects")
		}
	}
}
