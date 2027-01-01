package cli

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/server"
)

func TestHostedRelayConnect(t *testing.T) {
	home := newComputer(t)
	code := rand.Text()
	cfg := server.RelayConfig{Public: "relay.example.com:7421", Control: "relay.example.com:7422", Pin: strings.Repeat("a", 52), Token: rand.Text()}
	var hits atomic.Int32
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != "POST" || r.RequestURI != "/v1/relay" || r.Header.Get("Authorization") != "Bearer "+code {
			t.Error("wrong enrollment request")
			w.WriteHeader(400)
			return
		}
		json.NewEncoder(w).Encode(cfg)
	}))
	defer ts.Close()
	var out bytes.Buffer
	env := Env{Getenv: func(k string) string { return home[k] }, Stdout: &out, Stderr: &out}
	connect := func(extra ...string) error {
		env.Stdin = strings.NewReader(code + "\r\n")
		return connectHostedRelay(t.Context(), env, append([]string{"--service", ts.URL + "/"}, extra...), ts.Client().Transport)
	}
	if err := connect(); err != nil {
		t.Fatal(err)
	}
	path, err := hostedRelayPath(env)
	if err != nil {
		t.Fatal(err)
	}
	got, err := server.ReadRelay(path)
	if err != nil || *got != cfg {
		t.Fatalf("saved relay mismatch: %v", err)
	}
	if err := connect(); err == nil || hits.Load() != 1 {
		t.Fatal("existing relay must prevent redemption")
	}
	if err := connect("--replace"); err != nil || hits.Load() != 2 {
		t.Fatalf("explicit replacement: %v", err)
	}
	if strings.Contains(out.String(), code) || strings.Contains(out.String(), cfg.Token) || !strings.Contains(out.String(), "bonito up --hosted") {
		t.Fatal("unsafe or missing instructions")
	}
}

func TestHostedRelayRefusals(t *testing.T) {
	home := newComputer(t)
	code := rand.Text()
	for _, origin := range []string{"http://localhost", "https://name@host", "https://host/x", "https://host/?query", "https://host/#fragment"} {
		if r := bonito(home, code, "relay-connect", "--service", origin); r.status == 0 || !strings.Contains(r.errOut, "HTTPS service address") {
			t.Errorf("accepted %s or unexpected error", origin)
		}
	}
	var out bytes.Buffer
	env := Env{Getenv: func(k string) string { return home[k] }, Stdout: &out, Stderr: &out}
	path, err := hostedRelayPath(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := replaceFile(path, []byte("old")); err != nil {
		t.Fatal(err)
	}
	for _, status := range []int{200, 401, 307} {
		var hits atomic.Int32
		ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Location", "/redirect")
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"token":%q}`, code)
		}))
		env.Stdin = strings.NewReader(code)
		err := connectHostedRelay(t.Context(), env, []string{"--service", ts.URL, "--replace"}, ts.Client().Transport)
		ts.Close()
		if err == nil || hits.Load() != 1 || strings.Contains(out.String()+err.Error(), code) {
			t.Fatalf("unsafe response handling for HTTP %d", status)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != "old" {
			t.Fatal("previous relay damaged")
		}
		if files, _ := filepath.Glob(path + ".*"); len(files) != 0 {
			t.Fatal("temporary file left behind")
		}
	}
}

func TestHostedRelaySignupPreservesConfiguration(t *testing.T) {
	home := newComputer(t)
	var out bytes.Buffer
	env := Env{Getenv: func(k string) string { return home[k] }, Stdout: &out, Stderr: &out}
	path, err := hostedRelayPath(env)
	if err != nil {
		t.Fatal(err)
	}
	cfg := server.RelayConfig{Public: "relay.example.com:7421", Control: "relay.example.com:7422", Pin: strings.Repeat("a", 52), Token: rand.Text()}
	var hits atomic.Int32
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/signup" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected signup request")
		}
		if hits.Add(1) == 1 {
			lock, err := tryLock(filepath.Join(filepath.Dir(path), "hosted-relay.lock"))
			if err == nil {
				lock.Close()
				t.Error("concurrent enrollment possible during signup")
			}
		}
		reply := cfg
		if hits.Load() > 1 {
			reply.Pin = strings.Repeat("b", 52)
		}
		json.NewEncoder(w).Encode(reply)
	}))
	defer ts.Close()
	signup := func() error {
		return connectHostedRelay(t.Context(), env, []string{"--service", ts.URL, "--signup", "--replace"}, ts.Client().Transport)
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := signup(); err == nil || hits.Load() != 0 {
		t.Fatal("redeemed signup with unusable destination")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := signup(); err != nil {
		t.Fatal(err)
	}
	if err := signup(); err == nil || hits.Load() != 2 {
		t.Fatal("accepted invalid pin")
	}
	if saved, err := server.ReadRelay(path); err != nil || *saved != cfg {
		t.Fatalf("lost working configuration: %v", err)
	}
}

func TestHostedRelayPublicationFailure(t *testing.T) {
	home := newComputer(t)
	var out bytes.Buffer
	env := Env{Getenv: func(k string) string { return home[k] }, Stdout: &out, Stderr: &out}
	path, err := hostedRelayPath(env)
	if err != nil {
		t.Fatal(err)
	}
	cfg := server.RelayConfig{Public: "relay.example.com:7421", Control: "relay.example.com:7422", Pin: strings.Repeat("a", 52), Token: rand.Text()}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := replaceFile(path, []byte("other")); err != nil {
			t.Error(err)
		}
		json.NewEncoder(w).Encode(cfg)
	}))
	defer ts.Close()
	err = connectHostedRelay(t.Context(), env, []string{"--service", ts.URL, "--signup"}, ts.Client().Transport)
	files, _ := filepath.Glob(path + ".*")
	if err == nil || len(files) != 1 || !strings.Contains(err.Error(), filepath.Base(files[0])) || strings.Contains(err.Error(), cfg.Token) {
		t.Fatal("missing private recovery file or unsafe error")
	}
	if saved, err := server.ReadRelay(files[0]); err != nil || *saved != cfg {
		t.Fatalf("cannot recover enrollment: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "other" {
		t.Fatal("overwrote existing file")
	}
}
