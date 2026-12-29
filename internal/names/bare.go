package names

import (
	"strings"
	"unicode"
)

// Plain is a name as the least strict disk compares it: without case, invisible
// characters, trailing dots and spaces, and what follows a colon.
func Plain(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, name)
	name, _, _ = strings.Cut(Fold(name), ":")
	return strings.TrimRight(name, ". ")
}

const (
	hasHead = 1 << iota
	hasObjects
	hasRefs
	hasCommon
)

var bareParts = map[string]uint8{"head": hasHead, "objects": hasObjects, "refs": hasRefs, "commondir": hasCommon}

// Layout finds folders that git takes for a repository, although none is named
// .git, and whose config it then obeys. They hold HEAD next to objects and refs,
// or next to commondir, which names another place for those two. Without its HEAD
// such a folder is like any other.
type Layout map[string]uint8

// Add takes the path of a file or folder, with the folders it is in.
func (l Layout) Add(p string) {
	for start := 0; start <= len(p); {
		end := len(p)
		if i := strings.IndexByte(p[start:], '/'); i >= 0 {
			end = start + i
		}
		if part := barePart(p[start:end]); part != 0 {
			l[layoutKey(p[:start])] |= part
		}
		start = end + 1
	}
}

// Head reports whether p is the HEAD of such a folder. All paths have to be
// added before.
func (l Layout) Head(p string) bool {
	at := strings.LastIndexByte(p, '/') + 1
	if barePart(p[at:]) != hasHead {
		return false
	}
	has := l[layoutKey(p[:at])]
	return has&hasCommon != 0 || has&(hasObjects|hasRefs) == hasObjects|hasRefs
}

func barePart(name string) uint8 {
	if name == "" || !strings.ContainsRune("hHoOrRcC", rune(name[0])) && name[0] < 0x80 {
		return 0
	}
	return bareParts[Plain(name)]
}

func layoutKey(folder string) string {
	parts := strings.Split(folder, "/")
	for i, part := range parts {
		parts[i] = Plain(part)
	}
	return strings.Join(parts, "/")
}
