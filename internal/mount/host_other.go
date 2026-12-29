//go:build !darwin && !linux

package mount

import (
	"context"
	"errors"
	"runtime"

	"github.com/bonito-labs/drive/internal/mount/points"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

var errNoMount = errors.New("Bonito cannot show a drive as a folder on " + runtime.GOOS + " yet. Use bonito ls, cat and put, or the browser.")

func supported() error { return errNoMount }

func left(points.Point, below) bool { return false }

func unmount(context.Context, string, bool) error { return errNoMount }

func attach(context.Context, *vfs.FS, string, Options) (host, error) { return nil, errNoMount }
