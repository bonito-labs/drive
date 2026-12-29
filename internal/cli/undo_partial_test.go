package cli

import (
	"bytes"
	"flag"
	"io"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

func TestUndoReportsPartialProgress(t *testing.T) {
	plan := planFlags(flag.NewFlagSet("undo", flag.ContinueOnError))
	*plan.yes = true
	var out bytes.Buffer
	env := Env{Stdin: strings.NewReader(""), Stdout: &out, Stderr: io.Discard, Getenv: func(string) string { return "" }}
	err := plan.run(t.Context(), &fileCall{env: env, json: true}, true, func(history.Options) (history.Result, error) {
		return history.Result{Seqs: []int64{3}, Commits: []int64{5}, Done: []history.Step{{Path: "done.md"}}},
			api.Errorf(api.CodeStale, "The next file changed.")
	})
	if exitStatus(err) != ExitConflict || !strings.Contains(out.String(), "done.md") {
		t.Fatalf("missing result or wrong status: %s, %v", &out, err)
	}
	if got := message(err); !strings.Contains(got, "1 change") || !strings.Contains(got, "commit 5") ||
		!strings.Contains(got, "preview") || strings.Contains(got, "Run it again") {
		t.Fatalf("unsafe recovery advice: %s", got)
	}
}
