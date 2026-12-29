//go:build windows

package cli

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOrdinaryWindowsEditReplacementBytes(t *testing.T) {
	const path = "notes.txt"
	const original = "old\r\n"
	for _, tc := range []struct {
		name        string
		replacement string
		batch       string
		valid       bool
	}{
		{name: "UTF16 little endian", replacement: "\xff\xfen\x00e\x00w\x00"},
		{name: "UTF16 big endian", replacement: "\xfe\xff\x00n\x00e\x00w"},
		{name: "malformed UTF8", replacement: "n\xc3(w"},
		{name: "embedded zero", replacement: "ne\x00w"},
		{name: "JSON escaped zero", batch: "[{\"path\":\"notes.txt\",\"old\":\"old\",\"new\":\"ne\\u0000w\"}]"},
		{name: "empty replacement", valid: true},
		{name: "UTF8 and CRLF", replacement: "new \U0001f4dd\r\nsecond", valid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			before := r.write(path, original)
			seq := r.seq()
			var status int
			var out, diagnostic string
			if tc.batch != "" {
				status, out, diagnostic = r.cli(tc.batch, "edit", "--json-edits", "-")
			} else {
				local := filepath.Join(t.TempDir(), "Ivy's replacement.txt")
				payload := []byte(tc.replacement)
				if err := os.WriteFile(local, payload, 0o600); err != nil {
					t.Fatal(err)
				}
				status, out, diagnostic = r.cli("", "edit", path, "--old", "old", "--new-file", local)
				retained, err := os.ReadFile(local)
				if err != nil || !bytes.Equal(retained, payload) || sha256.Sum256(retained) != sha256.Sum256(payload) {
					t.Fatalf("replacement source changed: before %x after %x, error %v",
						sha256.Sum256(payload), sha256.Sum256(retained), err)
				}
			}
			after, err := r.seed.Stat(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			want := original
			if tc.valid {
				want = tc.replacement + "\r\n"
				if status != 0 || diagnostic != "" || after.Rev <= before.Rev || r.seq() <= seq {
					t.Errorf("valid edit: exit %d, stdout %q, stderr %q, revision %d -> %d, sequence %d -> %d",
						status, out, diagnostic, before.Rev, after.Rev, seq, r.seq())
				}
			} else {
				if status != ExitUsage || out != "" || !strings.Contains(diagnostic, "UTF-8") {
					t.Errorf("expected UTF-8 usage error, got exit %d, stdout %q, stderr %q", status, out, diagnostic)
				}
				if after.Rev != before.Rev || after.CID != before.CID || r.seq() != seq {
					t.Errorf("rejected edit changed the drive: %+v -> %+v, sequence %d -> %d", before, after, seq, r.seq())
				}
			}
			got := r.read(path)
			digest := sha256.Sum256([]byte(want))
			if after.ID != before.ID || got != want || after.CID != fmt.Sprintf("%x", digest) {
				t.Fatalf("entry %q -> %q, got bytes %x and CID %s, want bytes %x and CID %x",
					before.ID, after.ID, got, after.CID, want, digest)
			}
		})
	}
}

func TestOrdinaryWindowsEditRejectsPartialUTF8Match(t *testing.T) {
	r := newRig(t)
	const path, text = "report.txt", "caf\u00e9\r\n"
	before := r.write(path, text)
	seq := r.seq()
	local := filepath.Join(t.TempDir(), "fragment.txt")
	// The last byte of the accented character occurs exactly once.
	if err := os.WriteFile(local, []byte{0xa9}, 0o600); err != nil {
		t.Fatal(err)
	}
	status, out, diagnostic := r.cli("", "edit", path, "--old-file", local, "--new", "x")
	if status != ExitUsage || out != "" || !strings.Contains(diagnostic, "UTF-8") {
		t.Fatalf("expected UTF-8 usage error, got %d %q %q", status, out, diagnostic)
	}
	after, err := r.seed.Stat(t.Context(), path)
	if err != nil || after.ID != before.ID || after.Rev != before.Rev || after.CID != before.CID ||
		r.seq() != seq || r.read(path) != text {
		t.Fatalf("unexpected change after refused edit: %+v -> %+v, %v", before, after, err)
	}
}
