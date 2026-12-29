package cli

import (
	"io"
	"strings"
	"testing"
)

func TestUndoPreviewShowsNetEditsBeforeAsking(t *testing.T) {
	r := newRig(t)
	r.write("order.txt", "copies 10\nproof ready\nink blue\n")
	owner := r.drive
	r.agent()
	r.seed, r.drive = r.drive, owner
	r.write("order.txt", "copies 50\nproof ready\nink blue\n")
	const both = "copies 50\nproof ready\nink green\n"
	r.write("order.txt", both)
	person(t)
	old := isOutTerminal
	isOutTerminal = func(io.Writer) bool { return true }
	t.Cleanup(func() { isOutTerminal = old })

	status, out, prompt := r.cli("n\n", "undo", "--session", "s9")
	if status != 0 || out != "" || r.read("order.txt") != both {
		t.Fatalf("cancel: %d, %q, %q", status, out, prompt)
	}
	before, _, asked := strings.Cut(prompt, "Do this?")
	for _, want := range []string{"2  Ann (Codex CLI on studio)", "3  Ann (Codex CLI on studio)", "session s9", "-copies 50", "+copies 10", "-ink green", "+ink blue", "bonito diff --commit N", "bonito undo N"} {
		if !asked || !strings.Contains(before, want) {
			t.Fatalf("missing %q before question: %q", want, prompt)
		}
	}
	status, out, errOut := r.cli("", "undo", "2", "--dry-run")
	if status != 0 || errOut != "" || !strings.Contains(out, "-copies 50") || !strings.Contains(out, "+copies 10") || strings.Contains(out, "-ink green") || strings.Contains(out, "+ink blue") {
		t.Fatalf("commit preview: %d, %q, %q", status, out, errOut)
	}
	if status, _, prompt = r.cli("y\n", "undo", "2"); status != 0 || !strings.Contains(prompt, "-copies 50") || r.read("order.txt") != "copies 10\nproof ready\nink green\n" {
		t.Fatalf("commit confirmation: %d, %q", status, prompt)
	}
}

func TestUndoPreviewLimitsFileContents(t *testing.T) {
	r := newRig(t)
	r.write("memo", "previous\n")
	r.write("memo", "current\x1b[2J\n")
	person(t)
	old := isOutTerminal
	terminal := false
	isOutTerminal = func(io.Writer) bool { return terminal }
	t.Cleanup(func() { isOutTerminal = old })

	check := func(args ...string) string {
		t.Helper()
		status, out, errOut := r.cli("n\n", append([]string{"undo"}, args...)...)
		if status != 0 {
			t.Fatalf("%q: %d %q %q", args, status, out, errOut)
		}
		return out + errOut
	}
	redirected := check("2", "--dry-run") + check("2")
	terminal = true
	if got := redirected + check("2", "--dry-run", "--json") + check("2", "--json"); strings.Contains(got, "previous") || strings.Contains(got, "current") {
		t.Fatalf("file contents in redirected or JSON output: %q", got)
	}
	if got := check("2"); strings.Contains(got, "\x1b") || !strings.Contains(got, "-current") {
		t.Fatalf("terminal text: %q", got)
	}
	r.write("memo", "binary\x00payload")
	r.write("long", "a")
	r.write("long", strings.Repeat("x", 5000))
	if got := check("3", "5"); strings.Contains(got, "payload") || strings.Contains(got, "xxxxxxxx") || strings.Count(got, "not shown") != 2 {
		t.Fatalf("unavailable or long changes: %q", got)
	}
}

func TestUndoPreviewCountsOnlyMatchingFilesInFolder(t *testing.T) {
	r := newRig(t)
	r.write("posters/main.txt", "old\n")
	owner := r.drive
	r.agent()
	r.seed, r.drive = r.drive, owner
	r.write("posters/main.txt", "new\n")
	r.write("elsewhere.txt", "unrelated\n")
	old := isOutTerminal
	isOutTerminal = func(io.Writer) bool { return true }
	t.Cleanup(func() { isOutTerminal = old })
	status, out, errOut := r.cli("", "undo", "--dry-run", "--session", "s9", "--in", "posters")
	if status != 0 || !strings.Contains(out, "1 of 2 selected commits") || !strings.Contains(out, "-new") ||
		strings.Contains(out, "elsewhere") || strings.Contains(out, "3  Ann") || strings.Contains(out, "bonito undo N") {
		t.Fatalf("folder preview: %d, %q, %q", status, out, errOut)
	}
}
