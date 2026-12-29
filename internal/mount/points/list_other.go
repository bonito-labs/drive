//go:build !darwin

package points

import (
	"errors"
	"io/fs"
	"os"
)

func list() ([]Point, error) {
	table, err := os.ReadFile("/proc/self/mountinfo")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return mountinfo(string(table)), err
}

// SameDir compares two paths.
func SameDir(a, b string) bool { return a == b }
