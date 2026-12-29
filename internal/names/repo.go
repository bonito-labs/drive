package names

import (
	"strings"

	"github.com/bonito-labs/drive/internal/api"
)

// The names that version control keeps its data under, and the short names that
// Windows gives the same folders.
var repositories = map[string]bool{
	".git": true, ".hg": true, ".svn": true, ".jj": true, ".bzr": true,
	"git~1": true, "hg~1": true, "svn~1": true, "jj~1": true, "bzr~1": true,
}

// Repository reports whether git or another version control could take a name
// for the place it keeps its data, and so run what is in it. Names are compared
// as git does in verify_path, is_hfs_dotgit and is_ntfs_dotgit: macOS and
// Windows ignore case, Windows drops trailing dots and spaces, reads a colon as
// the start of a stream and a backslash as a separator, and HFS+ skips some
// characters that cannot be seen.
func Repository(name string) bool {
	for part := range strings.SplitSeq(name, `\`) {
		part, _, _ = strings.Cut(Fold(strings.Map(seen, part)), ":")
		if repositories[strings.TrimRight(part, ". ")] {
			return true
		}
	}
	return false
}

// seen drops the characters that HFS+ leaves out when it compares names.
func seen(r rune) rune {
	if r >= 0x200c && r <= 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x206a && r <= 0x206f || r == 0xfeff {
		return -1
	}
	return r
}

// Allow refuses a path that nothing may be made at, saved to or moved to. What a
// drive holds there already can still be read, moved out and deleted.
func Allow(p string) error {
	for part := range strings.SplitSeq(p, "/") {
		if Repository(part) {
			return api.Errorf(api.CodeBadName, "A drive takes nothing named %q, because git and tools like it run programs from there. Keep repositories outside the drive.", part)
		}
	}
	return nil
}
