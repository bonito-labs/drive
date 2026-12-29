//go:build !darwin

package store

import "os"

func syncEarly(f *os.File) error { return flush(f) }

func sameDevice(string, string) bool { return false }
