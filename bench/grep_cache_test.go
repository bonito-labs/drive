//go:build unix

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestGrepWithSharedTemp(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	// A file at the old shared location makes it unusable even when
	// this test runs as root, where chmod would be ineffective.
	old := filepath.Join(dir, "bonito-bench-corpus")
	if err := os.WriteFile(old, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var progress bytes.Buffer
	if status := run(t.Context(), []string{"-quick", "-only", "grep"}, io.Discard, &progress); status != 0 {
		t.Fatalf("exit %d: %s", status, progress.String())
	}
}
