package main

import (
	"bytes"
	"context"
	"io"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/server"
)

func TestRemoteHandoffs(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	s, err := server.New(server.Config{Data: t.TempDir(), Name: "benchmark"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ts := httptest.NewTLSServer(s)
	defer ts.Close()
	admin, err := s.Store.Setup(ctx, "benchmark", "setup")
	if err != nil {
		t.Fatal(err)
	}
	pin := client.Fingerprint(ts.Certificate())
	owner := client.New(client.Config{URL: ts.URL, Fingerprint: pin, Token: admin.Secret})
	info, err := owner.CreateDrive(ctx, "handoffs")
	if err != nil {
		t.Fatal(err)
	}
	c := remoteConfig{url: ts.URL, drive: info.ID, token: admin.Secret, pin: pin, shards: 1, run: api.NewKey()}
	o := options{Agents: 2, Rounds: 2, Bytes: 1024}
	local, err := measureRemote(ctx, o, c, io.Discard)
	if err != nil || local.Reads != 4 || local.Remote == nil || local.Remote.Coordination != 0 {
		t.Fatal(local, err)
	}
	if _, err := measureRemote(ctx, o, c, io.Discard); err == nil {
		t.Fatal("reused an existing run")
	}
	c.run = api.NewKey()
	c.shards = 2
	var wg sync.WaitGroup
	results := make([]report, c.shards)
	for i := range results {
		cfg := c
		cfg.shard = i
		token, err := owner.CreateToken(ctx, api.TokenRequest{Label: "worker", Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Write: true}}})
		if err != nil {
			t.Fatal(err)
		}
		cfg.token = token.Secret
		wg.Go(func() {
			r, err := measureRemote(ctx, o, cfg, io.Discard)
			if err != nil {
				t.Error(err)
				cancel()
				return
			}
			results[i] = r
		})
	}
	wg.Wait()
	for i, r := range results {
		if r.Remote == nil || r.Remote.Folder != "bonito-bench-"+c.run || r.Remote.Shard != i || r.Reads != 4 || r.Remote.Coordination <= 0 || r.Elapsed <= r.Remote.Coordination {
			t.Errorf("shard %d: %+v", i, r)
		}
	}
}

func TestRemoteValidation(t *testing.T) {
	c := remoteConfig{drive: "test", token: "test", url: "https://example.invalid", shards: 2, run: api.NewKey()}
	for _, invalid := range []func(*remoteConfig){
		func(c *remoteConfig) { c.run = "" }, func(c *remoteConfig) { c.run = "../other" }, func(c *remoteConfig) { c.shard = 2 },
		func(c *remoteConfig) { c.url = "http://example.invalid" }, func(c *remoteConfig) { c.url = "https://user@example.invalid" },
		func(c *remoteConfig) { c.drive = "" }, func(c *remoteConfig) { c.token = "" },
	} {
		cfg := c
		invalid(&cfg)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var log bytes.Buffer
		if _, err := measureRemote(ctx, options{1, 1, 16}, cfg, &log); err == nil || log.Len() != 0 {
			t.Fatal("invalid configuration allowed")
		}
	}
}
