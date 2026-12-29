package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

func TestUndoConfirmsOnlyReviewedCommits(t *testing.T) {
	for _, flags := range [][]string{
		{"--session", "s9"},
		{"--by", "codex", "--since", "1h", "--in", "reports"},
	} {
		t.Run(flags[0], func(t *testing.T) {
			r := newRig(t)
			person(t)
			r.write("reports/keep.md", "another author")
			owner := r.drive
			r.agent()
			r.seed, r.drive = r.drive, owner
			scoped := slices.Contains(flags, "--in")
			put := func(path string) api.Op {
				return api.Op{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 1, Inline: []byte("x")}}
			}
			ops := []api.Op{put("reports/first.md")}
			if scoped {
				ops = append(ops, put("outside.md"))
			}
			reviewed, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: ops})
			if err != nil {
				t.Fatal(err)
			}

			stdin, typed := io.Pipe()
			defer typed.Close()
			prompt := &asked{question: "Do this?", typed: typed}
			prompt.then = func(int) string {
				for i := range 25 {
					r.write(fmt.Sprintf("reports/new-%d.md", i), "later")
				}
				return "y\n"
			}
			var out bytes.Buffer
			env := Env{Stdin: stdin, Stdout: &out, Stderr: prompt, Getenv: func(string) string { return "" }}
			status := run(t.Context(), env, append([]string{"undo", "--json"}, flags...))
			if status != 0 || prompt.times != 1 || !strings.Contains(prompt.String(), "reports/first.md") || strings.Contains(prompt.String(), "outside.md") {
				t.Fatalf("status %d, prompt %q, result %s", status, prompt, &out)
			}
			var result history.Result
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(result.Seqs, []int64{reviewed.Seq}) || len(result.Done) != 1 {
				t.Errorf("reviewed one file in commit %d, undid %d files in commits %v", reviewed.Seq, len(result.Done), result.Seqs)
			}
			if _, err := r.drive.Stat(t.Context(), "reports/first.md"); api.CodeOf(err) != api.CodeNotFound {
				t.Errorf("reviewed file was not deleted: %v", err)
			}
			page, err := r.drive.List(t.Context(), api.ListOptions{Folder: "reports"})
			if err != nil || len(page.Entries) != 26 {
				t.Fatalf("want the original and 25 later files, got %d: %v", len(page.Entries), err)
			}
			if scoped && r.read("outside.md") != "x" {
				t.Error("undo reached outside the selected folder")
			}
		})
	}
}
