// Package points reads what is mounted on this computer. It never touches a
// mount: the process behind one may be dead.
package points

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Point is one mount.
type Point struct {
	ID   string // names the mount among those of its kind that are there now
	Dir  string
	Ours bool // a mount of Bonito, of this process or of another
}

// List returns all mounts. Of two on one folder, the later covers the other.
// Tests replace it.
var List = list

// On returns the mount that a program sees in dir.
func On(dir string) (Point, bool, error) {
	list, err := List()
	if err != nil {
		return Point{}, false, err
	}
	p, ok := top(list, Real(dir))
	return p, ok, nil
}

func top(list []Point, dir string) (found Point, ok bool) {
	for _, p := range list {
		if SameDir(p.Dir, dir) {
			found, ok = p, true
		}
	}
	return found, ok
}

// Find returns where a mount of ours is now, or "" when it is gone. Someone may
// have renamed a folder that it is in.
func Find(id string) (string, error) {
	list, err := List()
	for _, p := range list {
		if p.Ours && p.ID == id {
			return p.Dir, nil
		}
	}
	return "", err
}

// Mine returns the folder to unmount to take away a mount of ours, or "" when
// it is gone. Ask right before unmounting. It fails when another mount covers
// ours, since that one would go instead.
func Mine(id string) (string, error) {
	list, err := List()
	if err != nil || id == "" {
		return "", err
	}
	for _, p := range list {
		if !p.Ours || p.ID != id {
			continue
		}
		if seen, _ := top(list, p.Dir); seen != p {
			return "", fmt.Errorf("Something else is mounted on top of %s, so take that away first.", p.Dir)
		}
		return p.Dir, nil
	}
	return "", nil
}

// Around returns the mount of ours that dir is inside of.
func Around(dir string) (Point, bool, error) {
	list, err := List()
	if err != nil {
		return Point{}, false, err
	}
	for up := filepath.Dir(dir); ; up = filepath.Dir(up) {
		if p, ok := top(list, up); ok && p.Ours {
			return p, true, nil
		}
		if up == filepath.Dir(up) {
			return Point{}, false, nil
		}
	}
}

// Real follows links in the parents only: looking at dir itself would ask the
// mount, which may be dead.
func Real(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	if parent, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		abs = filepath.Join(parent, filepath.Base(abs))
	}
	return abs
}

// unescape undoes the octal escapes that Linux uses for spaces and the like.
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if c := (s[i+1]-'0')<<6 | (s[i+2]-'0')<<3 | (s[i+3] - '0'); s[i+1] >= '0' && s[i+1] <= '3' {
				b.WriteByte(c)
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// mountinfo reads the table of Linux.
func mountinfo(table string) []Point {
	var out []Point
	for line := range strings.Lines(table) {
		before, after, ok := strings.Cut(line, " - ")
		// Only ASCII spaces separate fields. Other whitespace can be part of a path.
		fields := strings.FieldsFunc(before, func(r rune) bool { return r == ' ' })
		if !ok || len(fields) < 5 {
			continue
		}
		kind, _, _ := strings.Cut(after, " ")
		out = append(out, Point{ID: fields[2], Dir: unescape(fields[4]), Ours: kind == LinuxType})
	}
	return out
}

// LinuxType is the type that a mount of ours has in the table of Linux.
const LinuxType = "fuse.bonito"
