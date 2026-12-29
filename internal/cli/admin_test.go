package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/store"
)

func TestAdmin(t *testing.T) {
	a := newComputer(t)
	if r := a.run("admin", "verify"); r.status == 0 || !strings.Contains(r.errOut, "no Bonito data") {
		t.Fatalf("verify without a server: %+v", r)
	}
	a.up(t)
	note := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(note, []byte("keep me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.ok(t, "put", note, "Drive/note.txt")
	if r := a.ok(t, "admin", "verify"); !strings.Contains(r.out, "All good. Drives: 1. ") {
		t.Fatalf("verify: %+v", r)
	}
	backup := filepath.Join(t.TempDir(), "backup")
	a.ok(t, "admin", "backup", backup)

	// The sign-in is lost, but not the data folder.
	if err := config.Update(func(k string) string { return a[k] }, func(c *config.Config) error { c.Servers, c.Default = nil, ""; return nil }); err != nil {
		t.Fatal(err)
	}
	if r := a.ok(t, "admin", "sign-in"); !strings.Contains(r.out, "Signed in to http://127.0.0.1:") {
		t.Fatalf("sign-in: %+v", r)
	}
	if got := a.ok(t, "cat", "Drive/note.txt").out; got != "keep me\n" {
		t.Fatalf("cat: %q", got)
	}

	if r := a.run("admin", "restore", backup); r.status == 0 || !strings.Contains(r.errOut, "in use") {
		t.Fatalf("restored over a running server: %+v", r)
	}
	a.ok(t, "drive", "delete", "--yes", "Drive")
	id := strings.Fields(strings.Split(a.ok(t, "admin", "drives").out, "\n")[1])[4]
	a.ok(t, "admin", "undelete", "Drive")
	a.ok(t, "admin", "limit", "Drive", "5MB")
	if got := a.ok(t, "cat", "Drive/note.txt").out; got != "keep me\n" {
		t.Fatalf("cat: %q", got)
	}
	a.ok(t, "drive", "delete", "--yes", "Drive")
	if r := a.run("admin", "purge", id); r.status == 0 {
		t.Fatalf("purged without asking: %+v", r)
	}
	a.ok(t, "admin", "purge", "--yes", id)
	if r := a.ok(t, "admin", "drives"); !strings.Contains(r.out, "No drives") {
		t.Fatalf("drives: %+v", r)
	}

	b := newComputer(t)
	b.ok(t, "admin", "restore", backup)
	if r := b.ok(t, "up"); !strings.Contains(r.errOut, "Signed this computer in as") {
		t.Fatalf("up after a restore: %+v", r)
	}
	if got := b.ok(t, "cat", "Drive/note.txt").out; got != "keep me\n" {
		t.Fatalf("cat after a restore: %q", got)
	}
	if r := b.ok(t, "person", "list"); !strings.Contains(r.out, "admin") {
		t.Fatalf("person list: %+v", r)
	}

	// Only once: signing out later stays.
	if err := config.Update(func(k string) string { return b[k] }, func(c *config.Config) error { c.Servers, c.Default = nil, ""; return nil }); err != nil {
		t.Fatal(err)
	}
	if r := b.run("up"); r.status == 0 || !strings.Contains(r.errOut, "bonito admin sign-in") {
		t.Fatalf("up signed in again: %+v", r)
	}
}

func TestSizes(t *testing.T) {
	for text, want := range map[string]int64{"500": 500, "500B": 500, "1.5gb": 1.5e9, "20 GB": 20e9, "3T": 3e12, "10k": 10e3} {
		if got, err := parseSize(text); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v", text, got, err)
		}
	}
	for _, bad := range []string{"", "GB", "-1GB", "0", "x", "1e99GB", "NaN", "Inf"} {
		if got, err := parseSize(bad); err == nil {
			t.Errorf("parseSize(%q) = %d", bad, got)
		}
	}
	for n, want := range map[int64]string{0: "0 B", 999: "999 B", 1000: "1.0 kB", 999_960: "1.0 MB", 20e9: "20.0 GB"} {
		if got := store.Size(n); got != want {
			t.Errorf("store.Size(%d) = %q", n, got)
		}
	}
}
