//go:build windows

package cli

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestOrdinaryWindowsImportMixedUnicodeClashes(t *testing.T) {
	r := newRig(t)
	root := t.TempDir()
	pairs := [][2]string{
		{"Cafe\u0301.txt", "CAF\u00c9.txt"},
		{"Strasse.txt", "Stra\u00dfe.txt"},
	}
	hashes := make(map[string][32]byte)
	for _, pair := range pairs {
		for _, name := range pair {
			data := []byte(name + "\r\n")
			f, err := os.OpenFile(filepath.Join(root, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatalf("create %s: %v", strconv.QuoteToASCII(name), err)
			}
			_, writeErr := f.Write(data)
			closeErr := f.Close()
			if writeErr != nil || closeErr != nil {
				t.Fatalf("write %q: %v, close: %v", name, writeErr, closeErr)
			}
			hashes[name] = sha256.Sum256(data)
		}
	}

	seq := r.seq()
	checkRetained := func() {
		t.Helper()
		if got := r.seq(); got != seq {
			t.Fatalf("drive sequence changed from %d to %d", seq, got)
		}
		files, err := os.ReadDir(root)
		if err != nil || len(files) != len(hashes) {
			t.Fatalf("unexpected source entries: %v, %v", files, err)
		}
		for _, file := range files {
			name := file.Name()
			want, ok := hashes[name]
			if !ok || !file.Type().IsRegular() {
				t.Fatalf("unexpected source filename or kind: %s", strconv.QuoteToASCII(name))
			}
			got, err := os.ReadFile(filepath.Join(root, name))
			if err != nil || sha256.Sum256(got) != want {
				t.Fatalf("source %q: SHA-256 %x, want %x, error %v", name, sha256.Sum256(got), want, err)
			}
		}
	}
	checkRetained()
	status, out, diagnostic := r.cli("", "import", "--dry-run", root)
	checkRetained()
	if status != 0 || !strings.Contains(out, "Unicode") || strings.Contains(out, "Names that differ only in case:") {
		t.Fatalf("dry run: exit %d, stdout %q, stderr %q", status, out, diagnostic)
	}
	for _, pair := range pairs {
		a, b := strconv.QuoteToASCII(pair[0]), strconv.QuoteToASCII(pair[1])
		found := false
		for line := range strings.SplitSeq(out, "\n") {
			if strings.Contains(line, a) && strings.Contains(line, b) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("no diagnostic pairs %s with %s in %q", a, b, out)
		}
	}

	status, summary := r.imported("--dry-run", root)
	checkRetained()
	if status != 0 || summary.Found != 2 || summary.Send != 2 || summary.Sent != 0 || len(summary.CaseClash) != 2 {
		t.Fatalf("JSON dry run: exit %d, %+v", status, summary)
	}
	for _, pair := range pairs {
		count := 0
		for _, clash := range summary.CaseClash {
			if clash.Path == pair[0] || clash.Path == pair[1] {
				count++
			}
		}
		if count != 1 {
			t.Errorf("expected one clash for %q, got %+v", pair, summary.CaseClash)
		}
	}
}
