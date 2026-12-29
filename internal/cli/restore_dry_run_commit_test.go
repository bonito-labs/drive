package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRestoreDryRunNamesChosenCommitAtTerminal(t *testing.T) {
	r, times := versions(t)
	old := isOutTerminal
	t.Cleanup(func() { isOutTerminal = old })
	var out, msg bytes.Buffer
	ask := func(terminal io.Writer, args ...string) string {
		t.Helper()
		out.Reset()
		msg.Reset()
		isOutTerminal = func(w io.Writer) bool { return w == terminal }
		env := Env{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &msg, Getenv: func(string) string { return "" }}
		if status := run(t.Context(), env, append([]string{"restore", "--dry-run"}, args...)); status != 0 {
			t.Fatalf("%v: %d %s", args, status, &msg)
		}
		return out.String()
	}
	args := []string{"--at", times[1].Format(time.RFC3339), "--to", "copy", "docs"}
	plain := ask(&out, args...)
	if msg.Len() != 0 || asOfLine.MatchString(plain) {
		t.Fatalf("redirected stderr: %q, %q", plain, &msg)
	}
	if got := ask(&msg, args...); got != plain {
		t.Fatalf("stdout changed: %q, want %q", got, plain)
	}
	n := named(t, msg.String())
	if n != 2 || r.head() != 3 {
		t.Fatalf("preview names %d, drive at %d", n, r.head())
	}
	if !json.Valid([]byte(ask(&msg, "--json", "--at", "1", "docs"))) || msg.Len() != 0 {
		t.Fatalf("JSON: %q, %q", &out, &msg)
	}
	ask(&msg, "--rev", "1", "docs/a.md")
	if msg.Len() != 0 || r.head() != 3 {
		t.Fatalf("revision preview: %q, drive at %d", &msg, r.head())
	}

	r.write("docs/a.md", "later")
	if status, _, errOut := r.cli("", "restore", "--yes", "--at", strconv.Itoa(n), "--to", "copy", "docs"); status != 0 {
		t.Fatalf("copy: %d %s", status, errOut)
	}
	if r.read("copy/a.md") != "v2" || r.read("docs/a.md") != "later" {
		t.Fatal("the copy did not match the preview, or the original changed")
	}
}
