//go:build unix

package gate

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/test/harness"
)

// mountedUndo gives two agents their own folders, the way bonito help says, and
// takes back the session of one.
func (g *gate) mountedUndo(h *harness.Home) {
	if help := g.run(h, "help"); !strings.Contains(help, "bonito mount --as AGENT") {
		g.broken("bonito help does not say how to keep writers apart")
	}
	text := func(change ...string) string {
		var b strings.Builder
		for _, line := range []string{"package a", "", "var a = 1", "", "var b = 1", "", "var c = 1", "", "var d = 1", "", "var e = 1", ""} {
			for i := 0; i < len(change); i += 2 {
				if line == change[i] {
					line = change[i+1]
				}
			}
			b.WriteString(line + "\n")
		}
		return b.String()
	}
	object := func(a, b string) string {
		return "{\n  \"a\": " + a + ",\n  \"x\": 1,\n  \"y\": 1,\n  \"b\": " + b + "\n}\n"
	}
	folder := map[string]string{}
	for agent, session := range map[string]string{"claude": "sess-A", "codex": "sess-B"} {
		g.run(h, "connect", agent, "--yes")
		folder[agent] = filepath.Join(h.Dir, "as-"+agent)
		h.Setenv("BONITO_SESSION", session)
		said := g.run(h, "mount", "--no-login", "--as", agent, folder[agent])
		if !strings.Contains(said, "bonito mount --as AGENT") {
			g.broken("mounting does not say how to keep writers apart: %q", said)
		}
	}
	h.Setenv("BONITO_SESSION", "")
	save := func(dir, name, content string) {
		g.must(os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
	// see waits until a folder, or the drive when dir is empty, holds content.
	see := func(dir, name, content string) {
		for end := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
			var got string
			if dir == "" {
				ctx, cancel := context.WithTimeout(g.ctx, time.Minute)
				got, _, _, _ = h.Run(ctx, "cat", name)
				cancel()
			} else {
				data, _ := os.ReadFile(filepath.Join(dir, name))
				got = string(data)
			}
			if got == content {
				return
			}
			if time.Now().After(end) {
				g.Fatalf("%s in %q is %q, not %q", name, dir, got, content)
			}
		}
	}
	a, b := folder["claude"], folder["codex"]
	before := map[string]string{"over.go": text(), "apart.go": text(), "over.json": object("1", "1")}
	byA := map[string]string{
		"over.go":   text("var a = 1", "var a = 2", "var c = 1", "var c = 2", "var e = 1", "var e = 2"),
		"apart.go":  text("var a = 1", "var a = 2"),
		"over.json": object("2", "2"),
	}
	byB := map[string]string{
		"over.go":   text("var a = 1", "var a = 2", "var c = 1", "var c = 3", "var e = 1", "var e = 2"),
		"apart.go":  text("var a = 1", "var a = 2", "var e = 1", "var e = 3"),
		"over.json": object("3", "2"),
	}
	// Use identical edits so only the file type changes how an overlap is handled.
	for _, files := range []map[string]string{before, byA, byB} {
		files["over.md"] = files["over.go"]
	}
	// The person makes the files, so they are not part of either session.
	for name, content := range before {
		ctx, cancel := context.WithTimeout(g.ctx, time.Minute)
		_, stderr, exit, err := h.RunInput(ctx, strings.NewReader(content+"\n"), "put", "-", name)
		cancel()
		g.must(err)
		if exit != 0 {
			g.Fatalf("put %s: %s", name, stderr)
		}
		see(a, name, content+"\n")
		see(b, name, content+"\n")
	}
	for name, content := range byA {
		save(a, name, content+"\n")
		see("", name, content+"\n")
		see(b, name, content+"\n")
	}
	for name, content := range byB {
		save(b, name, content+"\n")
		see("", name, content+"\n")
		see(a, name, content+"\n")
	}

	const others = "other programs using the same folder"
	undo := func(flag string, wantExit int) {
		ctx, cancel := context.WithTimeout(g.ctx, time.Minute)
		defer cancel()
		stdout, stderr, exit, err := h.Run(ctx, "undo", "--session", "sess-A", "--json", flag)
		g.must(err)
		g.Logf("bonito undo --session sess-A --json %s: exit %d\n%s%s", flag, exit, stdout, stderr)
		var result struct {
			Scope      string
			Done, Left []struct{ Path, Lines string }
		}
		g.must(json.Unmarshal([]byte(stdout), &result))
		if !strings.Contains(result.Scope, others) || !strings.Contains(result.Scope, "sess-A") {
			g.broken("undo %s says of its scope: %q", flag, result.Scope)
		}
		var done []string
		for _, item := range result.Done {
			done = append(done, item.Path)
		}
		slices.Sort(done)
		lines := map[string]string{}
		for _, left := range result.Left {
			lines[left.Path] = left.Lines
		}
		wantLeft := map[string]string{"over.md": "7", "over.go": "", "over.json": ""}
		if exit != wantExit || !slices.Equal(done, []string{"apart.go", "over.md"}) || len(result.Left) != len(wantLeft) || !maps.Equal(lines, wantLeft) {
			g.broken("undo %s ended with status %d, done %v, left %v", flag, exit, done, result.Left)
		}
	}
	undo("--dry-run", 0)
	undo("--yes", 4)
	for name, want := range map[string]string{
		"over.md":   text("var c = 1", "var c = 3") + "\n",
		"over.go":   byB["over.go"] + "\n", // code with an overlap stays whole
		"apart.go":  text("var e = 1", "var e = 3") + "\n",
		"over.json": byB["over.json"] + "\n",
	} {
		if got := g.run(h, "cat", name); got != want {
			g.broken("%s after the undo is %q, wanted %q", name, got, want)
		}
	}

	// Another program in A's folder cannot be told apart from A.
	save(a, "a.md", "by A\n")
	see("", "a.md", "by A\n")
	g.must(exec.CommandContext(g.ctx, "sh", "-c", `echo "by another program" > "$1"`, "sh", filepath.Join(a, "other.md")).Run())
	see("", "other.md", "by another program\n")
	ctx, cancel := context.WithTimeout(g.ctx, time.Minute)
	defer cancel()
	out, _, _, err := h.Run(ctx, "undo", "--session", "sess-A", "--dry-run")
	g.must(err)
	if !strings.Contains(out, others) || !strings.Contains(out, "other.md") {
		g.broken("the preview for a shared folder does not say what it covers: %q", out)
	}
	for _, dir := range folder {
		g.run(h, "unmount", dir)
	}
}
