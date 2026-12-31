//go:build !darwin

package store

import "errors"

func clone(string, string) error { return errors.ErrUnsupported }
