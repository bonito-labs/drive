//go:build windows

package cli

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestOrdinaryWindowsEditBatchRejectsZeroAtomically(t *testing.T) {
	r := newRig(t)
	a := r.write("a.txt", "red\r\n")
	b := r.write("b.txt", "blue\r\n")
	seq := r.seq()
	check := func(path, id, cid string, rev int64, want string, changed bool) {
		t.Helper()
		e, err := r.seed.Stat(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		if e.ID != id || (!changed && (e.Rev != rev || e.CID != cid)) ||
			(changed && (e.Rev <= rev || e.CID == cid)) {
			t.Fatalf("unexpected identity or revision for %s: %+v", path, e)
		}
		sum := sha256.Sum256([]byte(want))
		if got := r.read(path); got != want || sha256.Sum256([]byte(got)) != sum || e.CID != fmt.Sprintf("%x", sum) {
			t.Fatalf("%s bytes %q, CID %s, want %q and %x", path, got, e.CID, want, sum)
		}
	}
	const first = `[{"path":"a.txt","old":"red","new":"caf\u00e9\nnext"},`
	bad := first + `{"path":"b.txt","old":"blue","new":"sea\u0000foam"}]`
	status, out, diagnostic := r.cli(bad, "edit", "--json-edits", "-")
	if status != ExitUsage || out != "" || !strings.Contains(diagnostic, "UTF-8") || r.seq() != seq {
		t.Fatalf("invalid batch: exit %d, stdout %q, stderr %q, sequence %d -> %d", status, out, diagnostic, seq, r.seq())
	}
	check(a.Path, a.ID, a.CID, a.Rev, "red\r\n", false)
	check(b.Path, b.ID, b.CID, b.Rev, "blue\r\n", false)

	good := first + `{"path":"b.txt","old":"blue","new":"sea \ud83d\udcdd\r\nfoam"}]`
	status, out, diagnostic = r.cli(good, "edit", "--json-edits", "-")
	if status != 0 || diagnostic != "" || r.seq() != seq+1 {
		t.Fatalf("valid batch: exit %d, stdout %q, stderr %q, sequence %d -> %d", status, out, diagnostic, seq, r.seq())
	}
	check(a.Path, a.ID, a.CID, a.Rev, "caf\u00e9\r\nnext\r\n", true)
	check(b.Path, b.ID, b.CID, b.Rev, "sea \U0001f4dd\r\nfoam\r\n", true)
}
