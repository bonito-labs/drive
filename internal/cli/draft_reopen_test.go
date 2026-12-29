package cli

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

func TestDraftReopenedAtConfirmation(t *testing.T) {
	d := newDesk(t)
	d.ok("draft", "new", "work")
	d.at("team/work", "report", "draft")
	old := isTerminal
	isTerminal = func(io.Reader) bool { return true }
	defer func() { isTerminal = old }()

	in, typed := io.Pipe()
	defer in.Close()
	defer typed.Close()
	prompt := &asked{question: "Put this into the drive?", typed: typed, then: func(int) string {
		d.ok("draft", "drop", "work")
		d.ok("draft", "reopen", "work")
		return "y\n"
	}}
	var out strings.Builder
	env := Env{Stdin: in, Stdout: &out, Stderr: prompt, Getenv: d.getenv}
	status := run(t.Context(), env, []string{"draft", "accept", "work"})
	if status != ExitConflict || prompt.times != 1 || !strings.Contains(prompt.String(), "again") || out.Len() != 0 {
		t.Fatalf("accept from before the drop: %d, %q, %q", status, out.String(), prompt.String())
	}
	d.exits(ExitNotFound, "nothing there", "stat", "report")
	d.reads("team/work", "report", "draft")
	d.ok("draft", "accept", "work", "--yes")
	d.reads("team", "report", "draft")
}

func TestDraftReopenReceipt(t *testing.T) {
	d := newDesk(t)
	d.ok("draft", "new", "work")
	d.at("team/work", "report", "original")
	first := draftShown(t, d, "work")
	accepted := d.exits(0, "bonito undo 1 --drive local/"+first.Drive, "draft", "accept", "work", "--yes")
	_, undo, _ := strings.Cut(accepted.out, ": bonito ")
	r := d.ok("draft", "drop", "work")
	_, hint, _ := strings.Cut(r.errOut, ": bonito ")
	want := "draft reopen " + first.ID + " --drive local/" + first.Drive
	if strings.TrimSpace(hint) != want || strings.Contains(r.errOut, "signed in") {
		t.Fatalf("want %q in a signed-in receipt, got %q", want, r.errOut)
	}

	// Save another server after printing the command. Both have a draft named work.
	other := newDesk(t)
	other.ok("draft", "new", "work")
	other.at("team/work", "report", "unrelated")
	other.ok("draft", "drop", "work")
	second := computer(other.vars).saved(t)
	second.Name = "other"
	d.ok("drive", "rename", "team", "renamed")
	if err := config.Update(d.getenv, func(c *config.Config) error {
		c.Set(second)
		c.Default = "other/team"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d.ok(append(strings.Fields(undo), "--yes")...)
	d.exits(ExitNotFound, "nothing", "cat", "--drive", "local/renamed", "report")
	d.ok(strings.Fields(hint)...)
	d.reads("local/renamed/work", "report", "original")
	d.exits(ExitNotFound, "draft list --dropped --drive local/"+first.Drive, strings.Fields(hint)...)
	other.ok("draft", "reopen", "work")
	other.reads("team/work", "report", "unrelated")
}

func TestDraftReopenIDAndName(t *testing.T) {
	d := newDesk(t)
	d.ok("draft", "new", "work")
	d.at("team/work", "a", "original")
	first := draftShown(t, d, "work")
	d.ok("draft", "drop", "work")

	// A newer draft can be named after the ID in a receipt, even a missing ID.
	const missing = "dft_abcdefghijklmnop"
	for _, name := range []string{strings.ToUpper(first.ID), missing, "work"} {
		d.ok("draft", "new", name)
		d.at("team/"+name, "a", "newer")
		d.ok("draft", "drop", "team/"+name)
	}
	d.ok("draft", "reopen", first.ID)
	d.reads(first.ID, "a", "original")
	for _, id := range []string{first.ID, missing} {
		d.exits(ExitNotFound, "no dropped draft", "draft", "reopen", id)
	}
	d.ok("draft", "drop", "work")
	d.ok("draft", "reopen", "local/team/WORK")
	d.reads("team/work", "a", "newer")
}

func TestDraftReopenFromSandbox(t *testing.T) {
	d := newDesk(t)
	info, err := d.drive.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	token, err := d.owner.CreateToken(t.Context(), api.TokenRequest{
		Label: "writer", Kind: api.SandboxToken, TTL: time.Hour, Grants: []api.Grant{{Drive: info.ID, Write: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sandbox := &desk{t: t, vars: map[string]string{
		"BONITO_HOME": t.TempDir(), "BONITO_URL": d.url, "BONITO_TOKEN": token.Secret, "BONITO_DRIVE": info.ID,
	}}
	sandbox.ok("draft", "new", "work")
	r := sandbox.exits(0, "signed in", "draft", "drop", "work")
	_, hint, _ := strings.Cut(r.errOut, ": bonito ")
	if !strings.HasSuffix(strings.TrimSpace(hint), "--drive "+info.ID) {
		t.Fatalf("expected a bare parent ID, got %q", r.errOut)
	}
	sandbox.exits(ExitNotFound, "no dropped draft", strings.Fields(hint)...)
	d.ok(strings.Fields(hint)...)
}
