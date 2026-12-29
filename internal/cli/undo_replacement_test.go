package cli

import (
	"bytes"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestUndoConfirmationRejectsIdenticalReplacement(t *testing.T) {
	person(t)
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		// Both edits have the same revision and diff. Only the parent now
		// called cur determines which one is in the preview.
		edit := func(path string) api.Op {
			e := r.write(path, "before\n")
			return api.Op{Kind: api.OpPut, ID: e.ID, Base: e.Rev, Content: &api.Content{Size: 6, Inline: []byte("after\n")}}
		}
		a, b := edit("a/x.txt"), edit("b/x.txt")
		r.ops(a, b)
		r.rename("a", "cur")
		file := func(path string) api.Entry {
			t.Helper()
			e, err := r.seed.Stat(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			return e
		}
		rev := file("cur/x.txt").Rev
		stdin, typed := io.Pipe()
		defer stdin.Close()
		defer typed.Close()
		prompt := &asked{question: "Do this?", typed: typed}
		prompt.then = func(int) string { r.swap(); return "y\n" }
		var out bytes.Buffer
		env := Env{Stdin: stdin, Stdout: &out, Stderr: prompt, Getenv: func(string) string { return "" }}
		status := run(t.Context(), env, []string{"undo", "--in", "cur", strconv.FormatInt(rev, 10)})
		before, after, _ := strings.Cut(prompt.String(), "Do this?")
		if prompt.times != 1 || !strings.Contains(before, "cur/x.txt") || strings.Contains(before, "b/x.txt") ||
			status != ExitConflict || out.Len() != 0 || len(r.watch.sent) != 0 {
			t.Fatalf("status %d, prompt %q, output %q", status, prompt, &out)
		}
		for path, id := range map[string]string{"old/x.txt": a.ID, "cur/x.txt": b.ID} {
			if got := file(path); got.ID != id || got.Rev != rev || r.read(path) != "after\n" {
				t.Fatalf("unexpected file at %s: %s, rev %d", path, got.ID, got.Rev)
			}
		}
		if !strings.Contains(after, "Review it again") || !strings.Contains(after, "folder history") {
			t.Fatalf("the same preview can describe a different file, give a way to check: %q", after)
		}
	})
}
