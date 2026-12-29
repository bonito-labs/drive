package client

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestParseLink(t *testing.T) {
	code, print := strings.Repeat("c", 43), strings.Repeat("f", 52)
	for in, want := range map[string]Link{
		"https://host:7421/join#" + code + "." + print: {"https://host:7421", "join", code, print},
		" http://127.0.0.1:7420/signin#" + code + "\n": {"http://127.0.0.1:7420", "signin", code, ""},
		"https://example.com/drive/device#BCDF-GHJK":   {"https://example.com/drive", "device", "BCDF-GHJK", ""},
	} {
		if got, err := ParseLink(in); err != nil || got != want {
			t.Errorf("%q: %+v, %v", in, got, err)
		}
	}
	for in, say := range map[string]string{
		"https://host/join#" + code[:30]:                "cut off",
		"https://host/join#" + code + "." + print[:9]:   "cut off",
		"https://host/join#" + code + ".":               "cut off",
		"https://host/join":                             "cut off",
		"https://host/device#BCDF":                      "cut off",
		"https://host/join#" + code + "x":               "not a Bonito link",
		"https://host/join#" + code + "." + print + "x": "not a Bonito link",
		"https://host/other#" + code:                    "not a Bonito link",
		"host/join#" + code:                             "not a Bonito link",
		"ftp://host/join#" + code:                       "not a Bonito link",
		"https://host#" + code:                          "not a Bonito link",
	} {
		_, err := ParseLink(in)
		if err == nil || !strings.Contains(err.Error(), say) || strings.Contains(err.Error(), code[:20]) {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestPinning(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"user":{"name":"Ana"}}`)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	defer server.Close()
	right := Fingerprint(server.Certificate())
	if len(right) != fingerprintLength || right != strings.ToLower(right) {
		t.Fatal("fingerprint:", right)
	}

	me := func(cfg Config) (api.Me, error) { return New(cfg).Me(context.Background()) }
	if got, err := me(Config{URL: server.URL, Token: "t", Fingerprint: right}); err != nil || got.User.Name != "Ana" {
		t.Fatal("the right key:", err)
	}
	// A client that trusts the certificate the usual way still has to match the pin.
	wrong := strings.Repeat("a", fingerprintLength)
	for name, cfg := range map[string]Config{
		"wrong key":                  {URL: server.URL, Token: "t", Fingerprint: wrong},
		"wrong key, trusted anyway":  {URL: server.URL, Token: "t", Fingerprint: wrong, HTTP: server.Client()},
		"wrong key, own HTTP client": {URL: server.URL, Token: "t", Fingerprint: wrong, HTTP: &http.Client{}},
	} {
		before := hits.Load()
		if _, err := me(cfg); !errors.Is(err, ErrIdentity) || hits.Load() != before {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := me(Config{URL: server.URL, Token: "t", Patience: -1}); err == nil || errors.Is(err, ErrIdentity) || !strings.Contains(err.Error(), "not trusted") {
		t.Error("no key:", err)
	}
	if _, err := me(Config{URL: "http://192.0.2.7:7420", Token: "t", Fingerprint: right, Patience: -1}); err == nil || !strings.Contains(err.Error(), "https://") {
		t.Error("plain http elsewhere:", err)
	}

	print, trusted, err := Certificate(context.Background(), server.URL)
	if err != nil || trusted || print != right {
		t.Error("certificate:", print, trusted, err)
	}
	if _, _, err := Certificate(context.Background(), "http://127.0.0.1"); err == nil {
		t.Error("http has no certificate")
	}
}

// A resumed session skips certificate checks except VerifyConnection.
func TestPinningHoldsOnResumedSessions(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	cache := tls.NewLRUClientSessionCache(1)
	ask := func(fingerprint string) (resumed bool, err error) {
		cfg := pin(fingerprint)
		cfg.ClientSessionCache, cfg.ServerName = cache, "example.com"
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
		defer client.CloseIdleConnections()
		resp, err := client.Get(server.URL)
		if err != nil {
			return false, err
		}
		resp.Body.Close()
		return resp.TLS.DidResume, nil
	}
	right := Fingerprint(server.Certificate())
	if _, err := ask(right); err != nil {
		t.Fatal(err)
	}
	if resumed, err := ask(right); err != nil || !resumed {
		t.Fatal("not resumed, so this test shows nothing:", resumed, err)
	}
	if _, err := ask("other"); !errors.Is(err, ErrIdentity) {
		t.Error("resumed session with another key:", err)
	}
}

func TestOneUseCodesAreSentOnce(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.Copy(io.Discard, r.Body)
		// The request arrived and no reply did.
		panic(http.ErrAbortHandler)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	defer server.Close()
	cfg := Config{URL: server.URL}
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"redeem": func() error { _, err := Redeem(ctx, cfg, "code", "a"); return err },
		"join":   func() error { _, err := Join(ctx, cfg, "code", "a", "b"); return err },
		"device": func() error { return DecideDevice(ctx, cfg, "code", true) },
		"link":   func() error { _, err := SignInLink(ctx, cfg, 0); return err },
	} {
		hits.Store(0)
		if err := call(); err == nil || hits.Load() != 1 {
			t.Errorf("%s: sent %d times, %v", name, hits.Load(), err)
		}
	}
}
