//go:build windows

package cli

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestOrdinaryWindowsImportUnicodeClashDisplay(t *testing.T) {
	r := newRig(t)
	root := t.TempDir()
	const (
		nfc   = "caf\u00e9.txt"
		nfd   = "cafe\u0301.txt"
		plain = "cafe.txt"
	)
	originals := map[string][]byte{
		nfc:   []byte("composed\r\n"),
		nfd:   []byte("decomposed\r\n"),
		plain: []byte("plain\r\n"),
	}
	for name, data := range originals {
		f, err := os.OpenFile(filepath.Join(root, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			t.Fatalf("create %s separately: %v", strconv.QuoteToASCII(name), err)
		}
		_, writeErr := f.Write(data)
		closeErr := f.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("write %s: %v, close: %v", strconv.QuoteToASCII(name), writeErr, closeErr)
		}
	}

	seq := r.seq()
	checkRetained := func() {
		t.Helper()
		if got := r.seq(); got != seq {
			t.Fatalf("dry run changed drive sequence from %d to %d", seq, got)
		}
		entries, err := os.ReadDir(root)
		if err != nil || len(entries) != len(originals) {
			t.Fatalf("source entries: %v, error: %v", entries, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			want, ok := originals[name]
			if !ok || !entry.Type().IsRegular() {
				t.Fatalf("unexpected source entry %s", strconv.QuoteToASCII(name))
			}
			got, err := os.ReadFile(filepath.Join(root, name))
			if err != nil || !bytes.Equal(got, want) || sha256.Sum256(got) != sha256.Sum256(want) {
				t.Fatalf("source %s: got SHA-256 %x, want %x, error: %v",
					strconv.QuoteToASCII(name), sha256.Sum256(got), sha256.Sum256(want), err)
			}
		}
	}
	checkRetained()
	status, out, errOut := r.cli("", "import", "--dry-run", root)
	checkRetained()
	if status != 0 || !strings.Contains(out, "Unicode") || strings.Contains(out, "Names that differ only in case:") {
		t.Errorf("unexpected dry-run diagnostic: exit %d, stdout %q, stderr %q", status, out, errOut)
	}
	for _, name := range []string{nfc, nfd} {
		if escaped := strconv.QuoteToASCII(name); !strings.Contains(out, escaped) {
			t.Errorf("missing distinguishable spelling %s in %q", escaped, out)
		}
	}

	status, summary := r.imported("--dry-run", root)
	checkRetained()
	if status != 0 || summary.Found != 2 || summary.Send != 2 || summary.Sent != 0 || len(summary.CaseClash) != 1 {
		t.Fatalf("unexpected JSON summary: exit %d, %+v", status, summary)
	}
	// WalkDir orders the decomposed spelling first. The unaccented
	// filename is a separate entry and must never be reported as a clash.
	if clash := summary.CaseClash[0]; clash.Path != nfc || clash.Error == "" {
		t.Fatalf("wrong collision in JSON: %+v", clash)
	}
}
