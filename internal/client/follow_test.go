package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func movedTo(url, fingerprint string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		e := api.Errorf(api.CodeMoved, "moved")
		e.Moved = &api.Move{URL: url, Fingerprint: fingerprint}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(e.Status())
		json.NewEncoder(w).Encode(map[string]any{"error": e})
	}
}

// taker answers as a server, and counts the tokens it is shown.
func taker(shown *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			shown.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{}`))
	}
}

type to struct{ server *httptest.Server }

func (t to) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Host = strings.TrimPrefix(t.server.URL, "http://")
	return http.DefaultTransport.RoundTrip(r)
}

func TestMovedIsFollowedOnce(t *testing.T) {
	var shown atomic.Int32
	target := httptest.NewTLSServer(taker(&shown))
	defer target.Close()
	print := Fingerprint(target.Certificate())
	old := httptest.NewServer(movedTo(target.URL, print))
	defer old.Close()
	var saved []string
	a := New(Config{URL: old.URL, Token: "t", Moved: func(url, fp string) { saved = append(saved, url+" "+fp) }})
	for range 3 {
		if _, err := a.Me(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if shown.Load() != 3 || len(saved) != 1 || saved[0] != target.URL+" "+print {
		t.Fatal(shown.Load(), saved)
	}
}

func TestMovedIsNotBelieved(t *testing.T) {
	var shown atomic.Int32
	plain := httptest.NewServer(taker(&shown))
	defer plain.Close()
	fake := httptest.NewTLSServer(taker(&shown))
	defer fake.Close()
	for name, test := range map[string]struct {
		old, to, fingerprint string
		client               bool
	}{
		"to http elsewhere":          {to: "http://drive.example.com"},
		"to another certificate":     {to: fake.URL, fingerprint: strings.Repeat("a", 52)},
		"to a certificate of nobody": {to: fake.URL},
		"to an address with a name":  {to: "https://user@" + strings.TrimPrefix(fake.URL, "https://")},
		"from a server over http":    {old: "http://drive.example.com", to: plain.URL, client: true},
	} {
		old := httptest.NewServer(movedTo(test.to, test.fingerprint))
		cfg := Config{URL: old.URL, Token: "t", Patience: -1, Moved: func(string, string) { t.Error(name, "was saved") }}
		if test.client {
			cfg.URL, cfg.HTTP = test.old, &http.Client{Transport: to{old}}
		}
		if _, err := New(cfg).Me(context.Background()); err == nil {
			t.Error(name, "was followed")
		}
		old.Close()
	}
	if shown.Load() != 0 {
		t.Fatal("the token was shown", shown.Load(), "times")
	}
}

func TestMovedInALoop(t *testing.T) {
	var one, two *httptest.Server
	var asked atomic.Int32
	one = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		movedTo(two.URL, "")(w, r)
	}))
	defer one.Close()
	two = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		movedTo(one.URL, "")(w, r)
	}))
	defer two.Close()
	a := New(Config{URL: one.URL, Token: "t", Moved: func(string, string) { t.Error("saved") }})
	for range 3 {
		_, err := a.Me(context.Background())
		var refusal *api.Error
		if !errors.As(err, &refusal) || refusal.Code != api.CodeUnavailable {
			t.Fatal(err)
		}
	}
	if asked.Load() > 8 {
		t.Fatal("asked", asked.Load(), "times")
	}
}
