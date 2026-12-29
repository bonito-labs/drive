package cli

import (
	"strings"
	"testing"
)

// NTFS can store both of these 256-byte names. Only one fits the drive
// after NFC normalization, and the other must not block its sibling.
func TestImportNameLengthAfterNormalization(t *testing.T) {
	r := newRig(t)
	tail := strings.Repeat("界", 83) + ".txt"
	decomposed := "a\u030a" + tail
	tooLong := "一" + tail
	root := folder(t, map[string]string{decomposed: "fits", tooLong: "too long"})
	check := func(s importSummary) {
		t.Helper()
		if s.Found != 1 || s.Send != 1 || len(s.CannotStore) != 1 || s.CannotStore[0].Path != tooLong {
			t.Fatalf("import: %+v", s)
		}
	}
	status, preview := r.imported("--dry-run", root)
	check(preview)
	if status != 0 || preview.Sent != 0 || r.seq() != 0 {
		t.Fatalf("preview: %d %+v", status, preview)
	}
	status, applied := r.imported(root)
	check(applied)
	if status != ExitFailed || applied.Sent != 1 || r.read("å"+tail) != "fits" {
		t.Fatalf("import: %d %+v", status, applied)
	}
}
