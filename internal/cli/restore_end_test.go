package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestRestoreSaysWhatAccessCameBack(t *testing.T) {
	a := newComputer(t)
	a.up(t)
	a.ok(t, "token", "create", "--label", "helper")
	backup := filepath.Join(t.TempDir(), "backup")
	a.ok(t, "admin", "backup", backup)

	plain := newComputer(t).ok(t, "admin", "restore", backup).out
	for _, want := range []string{"The backup is from 2", "removed since then is back", "token list", "person list", "--end-tokens", "--end-all"} {
		if !strings.Contains(plain, want) {
			t.Errorf("restore does not say %q: %s", want, plain)
		}
	}

	b := newComputer(t)
	if r := b.ok(t, "admin", "restore", "--end-all", backup); !strings.Contains(r.out, "Every sign-in, token, link and invitation is ended") {
		t.Fatalf("restore --end-all: %+v", r)
	}
	if r := b.ok(t, "up"); !strings.Contains(r.errOut, "Signed this computer in as") {
		t.Fatalf("up after ending every sign-in: %+v", r)
	}
	if r := b.ok(t, "token", "list"); strings.Contains(r.out, "helper") {
		t.Fatalf("the token of the agent is back: %+v", r)
	}
}
