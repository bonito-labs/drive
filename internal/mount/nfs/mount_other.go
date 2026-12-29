//go:build !darwin

package nfs

import (
	"context"
	"errors"
)

var errNoMount = errors.New("nfs: mounting is only supported on macOS")

// Mount is only supported on macOS.
func (s *Server) Mount(context.Context, string) error { return errNoMount }

// Unmount is only supported on macOS.
func Unmount(context.Context, string, bool) error { return errNoMount }
