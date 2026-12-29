//go:build !linux

package cli

import "context"

// Only Linux has the service: see service_linux.go.

func managed() bool { return false }

func serviceUp(context.Context, Env, upOptions) (bool, error) { return false, nil }

func serviceDown(context.Context, Env, string) (bool, error) { return false, nil }

func asService(_ string, env Env) (Env, func() error, error) {
	return env, func() error { return nil }, nil
}
