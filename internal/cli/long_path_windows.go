package cli

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// longParent spells out short names such as RUNNER~1 in the folders above p.
// Those belong to the user's own path, not to a file of the drive.
func longParent(p string) string {
	rest := filepath.Base(p)
	for dir := filepath.Dir(p); ; dir = filepath.Dir(dir) {
		if long, err := longPath(dir); err == nil {
			return filepath.Join(long, rest)
		}
		if dir == filepath.Dir(dir) {
			return p
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

func longPath(p string) (string, error) {
	from, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetLongPathName(from, &buf[0], uint32(len(buf)))
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			return windows.UTF16ToString(buf[:n]), nil
		}
		buf = make([]uint16, n)
	}
}
