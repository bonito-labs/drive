package cli

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/config"
)

func TestNamedMCPReconnectHint(t *testing.T) {
	d := newDesk(t)
	d.ok("connect", "codex", "--yes")
	d.ok("connect", "codex", "--name", "evening", "--yes")
	const key = "codex.evening"
	const hint = "bonito connect codex --name evening"
	check := func() {
		t.Helper()
		if got := d.ask(key, "list", nil); !strings.Contains(got, hint) {
			t.Fatalf("want %q in %q", hint, got)
		}
	}

	cfg, err := config.Load(d.getenv)
	if err != nil {
		t.Fatal(err)
	}
	// An offline disconnect clears the local secret before it can revoke the token.
	a := d.access(key)
	a.Server.Token = ""
	if err := a.save(cfg, key); err != nil {
		t.Fatal(err)
	}
	check()
	d.ok("disconnect", "codex", "--name", "evening", "--yes")
	check()
	d.ok(append(strings.Fields(hint)[1:], "--yes")...)
	d.saved(key, "after.md")
	d.saved("codex", "default.md")
}
