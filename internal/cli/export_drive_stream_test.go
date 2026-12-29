package cli

import (
	"strings"
	"testing"
)

func TestExportGitStreamDriveName(t *testing.T) {
	r := newRig(t)
	for _, p := range []string{"a:b.txt", "é:e.txt", "docs/a:b.txt"} {
		if status, out, errOut := r.cli("value\n", "put", "-", "./"+p); status != 0 {
			t.Fatalf("put %s: %d %q %q", p, status, out, errOut)
		}
		r.expect(0, "value\n", "", "cat", "--raw", "./"+p)
	}
	for _, part := range []string{".", "./docs"} {
		n, stream, errOut := r.cli("", "export", "--git", "-", part)
		if n != 0 || errOut != "" || !strings.HasSuffix(stream, "done\n") ||
			!strings.Contains(stream, "M 100644 :1 \"a:b.txt\"\n") || !strings.Contains(stream, "data 6\nvalue\n") {
			t.Fatalf("%s: status %d, stderr %q, stream %q", part, n, errOut, stream)
		}
		if part == "." && !strings.Contains(stream, "M 100644 :1 \"é:e.txt\"\n") {
			t.Error("lost the multibyte name")
		}
	}
}
