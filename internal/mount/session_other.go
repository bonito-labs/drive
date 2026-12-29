//go:build !darwin

package mount

import "os"

func markSession(string) (*os.File, error)                  { return nil, nil }
func Interrupted(string) ([]string, error)                  { return nil, nil }
func FindReview(string, string, bool) (func() error, error) { return nil, nil }
