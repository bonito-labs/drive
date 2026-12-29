package cli

import (
	"path/filepath"
	"testing"
)

// Windows also keeps these names for devices.
func TestExportReservedNames(t *testing.T) {
	names := []string{"COM¹", "com².log", "LPT³", "CONIN$", "conout$.txt", "con .txt"}
	for _, name := range names {
		if got := safeName(name, "windows"); got != "_"+name {
			t.Errorf("%q is written as %q", name, got)
		}
		if got := safeName(name, "linux"); got != name {
			t.Errorf("%q is written as %q on linux", name, got)
		}
	}
	for _, name := range []string{"com", "com10", "coma", "conin", "console"} {
		if got := safeName(name, "windows"); got != name {
			t.Errorf("%q is written as %q", name, got)
		}
	}
	r := newRig(t)
	for _, name := range names {
		r.write(name, name)
	}
	if status, out, errOut := r.cli("", "export", filepath.Join(t.TempDir(), "out")); status != 0 {
		t.Errorf("export: %d %q %q", status, out, errOut)
	}
}
