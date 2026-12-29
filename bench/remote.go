//go:build unix

package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/test/harness"
)

type remoteTarget struct {
	url, token string
	server     *harness.Server // nil for a server somebody else runs
}

func urlTarget(url, token string) (target, error) { return &remoteTarget{url: url, token: token}, nil }

func serveTarget(ctx context.Context, built string) (target, error) {
	s, err := harness.Start(ctx, harness.Options{Bin: built})
	if err != nil {
		return nil, err
	}
	return &remoteTarget{url: s.URL, token: s.Token, server: s}, nil
}

func (t *remoteTarget) account(url string) api.Account {
	return client.New(client.Config{URL: url, Token: t.token})
}

func (t *remoteTarget) newDrive(ctx context.Context) (drive, error) {
	info, err := t.account(t.url).CreateDrive(ctx, "bench-"+strings.ToLower(rand.Text()[:10]))
	if err != nil {
		return nil, fmt.Errorf("create a drive on %s: %w", t.url, err)
	}
	return &remoteDrive{t, info.ID}, nil
}

func (t *remoteTarget) close() error {
	if t.server == nil {
		return nil
	}
	return t.server.Close()
}

type remoteDrive struct {
	t  *remoteTarget
	id string
}

func (d *remoteDrive) server() *harness.Server { return d.t.server }

func (d *remoteDrive) open(ctx context.Context) (api.Drive, error) {
	return d.t.account(d.t.url).Open(ctx, d.id)
}

func (d *remoteDrive) remove(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return d.t.account(d.t.url).DeleteDrive(ctx, d.id)
}

// openWire is open through a proxy, to count what really crosses the network.
// It works for plain HTTP only: TLS would not match the proxy's address.
func (d *remoteDrive) openWire(ctx context.Context) (api.Drive, func() int64, func(), error) {
	if !strings.HasPrefix(d.t.url, "http://") {
		return nil, nil, nil, errors.New("not plain http")
	}
	p, err := harness.NewProxy(d.t.url)
	if err != nil {
		return nil, nil, nil, err
	}
	client, err := d.t.account(p.URL).Open(ctx, d.id)
	if err != nil {
		p.Close()
		return nil, nil, nil, err
	}
	return client, func() int64 { return p.Bytes(harness.FromServer) }, func() { p.Close() }, nil
}
