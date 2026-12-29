//go:build !linux

package fuse

import (
	"context"
	"errors"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

var errNotLinux = errors.New("FUSE mounts work only on Linux")

// Server is a running mount.
type Server struct{}

func Mount(Options, string) (*Server, error)          { return nil, errNotLinux }
func (s *Server) Notify(fsys.Event)                   {}
func (s *Server) Wait()                               {}
func (s *Server) Unmount(context.Context, bool) error { return errNotLinux }
func Unmount(context.Context, string, bool) error     { return errNotLinux }
