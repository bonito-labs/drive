package points

import (
	"regexp"
	"strings"
	"syscall"
)

const noWait = 2

// The server makes such a name for every mount, and no two are the same.
var source = regexp.MustCompile(`^127\.0\.0\.1:/[0-9a-f]{32}/`)

func list() ([]Point, error) {
	n, err := syscall.Getfsstat(nil, noWait)
	if err != nil {
		return nil, err
	}
	table := make([]syscall.Statfs_t, n+16)
	if n, err = syscall.Getfsstat(table, noWait); err != nil {
		return nil, err
	}
	out := make([]Point, n)
	for i, m := range table[:n] {
		from := text(m.Mntfromname[:])
		out[i] = Point{from, text(m.Mntonname[:]), text(m.Fstypename[:]) == "nfs" && source.MatchString(from)}
	}
	return out, nil
}

func text(name []int8) string {
	var out []byte
	for _, c := range name {
		if c == 0 {
			break
		}
		out = append(out, byte(c))
	}
	return string(out)
}

// SameDir compares two paths as the disks of a Mac do.
func SameDir(a, b string) bool { return strings.EqualFold(a, b) }
