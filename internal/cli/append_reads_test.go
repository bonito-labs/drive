package cli

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestAppendKeepsEachWritersReads(t *testing.T) {
	d := newDesk(t)
	stat := func(path string) api.Entry {
		t.Helper()
		e, err := d.drive.Stat(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	d.at("team", "rows", "seed\n")
	d.at("team", "input", "one\n")
	d.ok("connect", "claude", "--yes")

	// Same session name, different tokens. Each writer saw a different revision.
	d.vars["BONITO_SESSION"] = "work"
	d.reads("team", "input", "one\n")
	first := stat("input")
	d.vars["BONITO_SESSION"] = "peer"
	d.at("team", "input", "two\n")
	second := stat("input")
	d.vars["BONITO_SESSION"] = "work"
	if got := d.ask("claude", "read", map[string]any{"path": "input"}); !strings.Contains(got, "two") {
		t.Fatal(got)
	}
	d.vars["BONITO_SESSION"] = "peer"
	d.at("team", "input", "three\n")
	seq := stat("input").Rev

	check := func(who string, source api.Entry, body string) {
		t.Helper()
		seq++
		rows := stat("rows")
		commit, err := d.drive.CommitAt(t.Context(), seq)
		if err != nil || rows.Rev != seq || commit.Actor.Session != "work" || commit.Message != who {
			t.Fatalf("%s: rows rev %d, want commit %d, got %+v, %v", who, rows.Rev, seq, commit, err)
		}
		want := api.Read{ID: source.ID, Rev: source.Rev}
		if len(commit.Reads) != 1 || commit.Reads[0] != want {
			t.Errorf("%s: reads %v, want only %v", who, commit.Reads, want)
		}
		_, data, err := api.ReadFile(t.Context(), d.drive, rows.ID, seq, 128)
		if err != nil || string(data) != body {
			t.Fatalf("%s: rows %q, want %q, %v", who, data, body, err)
		}
		t.Logf("%s commit %d read input rev %d, rows %q", who, seq, source.Rev, data)
	}

	d.vars["BONITO_SESSION"] = "work"
	if r := bonito(d.vars, "a", "append", "rows", "-m", "cli"); r.status != 0 {
		t.Fatal(r)
	}
	check("cli", first, "seed\na\n")
	// ask starts a new stdio server, so the read has to survive a restart.
	got := d.ask("claude", "write", map[string]any{"path": "rows", "append": true, "content": "b", "message": "mcp"})
	if !strings.Contains(got, "Appended") {
		t.Fatal(got)
	}
	check("mcp", second, "seed\na\nb\n")
	d.exits(0, "changed   input", "history", "--inputs", "rows")
}
