//go:build unix

package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// target is what is being measured.
type target interface {
	// newDrive makes an empty drive.
	newDrive(ctx context.Context) (drive, error)
	close() error
}

// drive is one drive of a target. Each open is one more client of it.
type drive interface {
	open(ctx context.Context) (api.Drive, error)
	remove(ctx context.Context) error
}

type memTarget struct{}

func (memTarget) newDrive(context.Context) (drive, error) {
	return memDrive{apitest.NewMem("bench")}, nil
}
func (memTarget) close() error { return nil }

type memDrive struct{ m *apitest.Mem }

func (d memDrive) open(context.Context) (api.Drive, error) {
	return d.m.Open(apitest.Grant{Actor: api.Actor{User: "usr_bench", Name: "bench"}}), nil
}
func (memDrive) remove(context.Context) error { return nil }

func openTarget(ctx context.Context, name, built string) (target, error) {
	switch {
	case name == "mem":
		return memTarget{}, nil
	case name == "serve":
		return serveTarget(ctx, built)
	case strings.HasPrefix(name, "http://"), strings.HasPrefix(name, "https://"):
		token := os.Getenv("BONITO_TOKEN")
		if token == "" {
			return nil, fmt.Errorf("set BONITO_TOKEN to a token of %s", name)
		}
		return urlTarget(name, token)
	}
	return nil, fmt.Errorf("-target is mem, serve or a URL, not %q", name)
}
