//go:build unix

package gate

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/bonito-labs/drive/test/harness"
)

// connected starts the MCP server of an agent the way bonito connect configured
// it for Claude Code, under its own name and so with its own token.
func (g *gate) connected(h *harness.Home, name string) *agent {
	g.Helper()
	g.run(h, "connect", "claude", "--yes", "--name", name)
	data, err := os.ReadFile(filepath.Join(h.Dir, ".claude.json"))
	g.must(err)
	var file struct{ McpServers map[string]entry }
	g.must(json.Unmarshal(data, &file))
	e := file.McpServers[name]
	cmd := exec.CommandContext(g.ctx, e.Command, e.Args...)
	cmd.Env = []string{"HOME=" + h.Dir, "PATH=/usr/bin:/bin"}
	for k, v := range e.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	a, err := startAgent(cmd)
	g.must(err)
	g.Cleanup(a.close)
	return a
}

func TestUndoEndToEnd(t *testing.T) {
	g := start(t)
	h := g.home()
	g.run(h, "up", "--listen", "127.0.0.1:0")

	put := func(name, content string) {
		ctx, cancel := context.WithCancel(g.ctx)
		defer cancel()
		_, stderr, exit, err := h.RunInput(ctx, strings.NewReader(content), "put", "--replace", "-", name)
		g.must(err)
		if exit != 0 {
			g.Fatalf("put %s: %s", name, stderr)
		}
	}
	// The person types at this computer.
	edit := func(name, from, to string) {
		content := g.run(h, "cat", name)
		if !strings.Contains(content, from) {
			g.Fatalf("%s has no %q: %q", name, from, content)
		}
		put(name, strings.Replace(content, from, to, 1))
	}
	tool := func(a *agent, name string, args map[string]any) {
		_, err := a.tool(name, args)
		g.must(err)
	}
	// An agent reads before it writes, or its change is taken for a stale one.
	change := func(a *agent, path, from, to string) {
		tool(a, "read", map[string]any{"path": path})
		tool(a, "edit", map[string]any{"path": path, "old_text": from, "new_text": to})
	}

	put("plan.md", "one\n\ntwo\n\nthree\n\nfour\n\nfive\n\nsix\n\nseven\n")
	put("shared.md", "title\n\nbody\n")
	one, two := g.connected(h, "first"), g.connected(h, "second")

	change(one, "plan.md", "two", "two, by agent one")
	change(two, "plan.md", "three", "three, by agent two")
	edit("plan.md", "four", "four, by the person")
	change(one, "plan.md", "five", "five, by agent one")
	tool(one, "write", map[string]any{"path": "only-one.md", "content": "made by agent one\n"})
	change(two, "plan.md", "six", "six, by agent two")
	edit("plan.md", "seven", "seven, by the person")
	// Agent two builds on a line of agent one: that file cannot be taken back.
	change(one, "shared.md", "body", "body from agent one")
	change(two, "shared.md", "body from agent one", "body from agent one, improved by agent two")
	edit("shared.md", "title", "title, by the person")

	want := "one\n\ntwo\n\nthree, by agent two\n\nfour, by the person\n\nfive\n\nsix, by agent two\n\nseven, by the person\n"
	shared := g.run(h, "cat", "shared.md")

	var session string
	for line := range strings.Lines(g.run(h, "history", "--json")) {
		// Whatever shape a line has, the session of the file only agent one made.
		var change any
		g.must(json.Unmarshal([]byte(line), &change))
		if strings.Contains(line, "only-one.md") {
			session = find(change, "session")
		}
	}
	if session == "" {
		g.Fatalf("history names no session for only-one.md")
	}
	ctx, cancel := context.WithCancel(g.ctx)
	defer cancel()
	// 4 is the status of an undo that had to leave a file alone.
	out, stderr, exit, err := h.Run(ctx, "undo", "--session", session, "--yes")
	g.must(err)
	out += stderr
	if exit != 4 {
		g.broken("undo ended with status %d, not the one for a file left alone", exit)
	}
	g.Logf("bonito undo --session %s:\n%s", session, out)

	if got := g.run(h, "cat", "plan.md"); got != want {
		g.broken("plan.md after the undo is %q, wanted %q", got, want)
	}
	if got := g.run(h, "cat", "shared.md"); got != shared {
		g.broken("shared.md, where agent two built on agent one, changed to %q", got)
	}
	if !strings.Contains(out, "shared.md") {
		g.broken("the undo did not say that it left shared.md alone")
	}
	if list := g.run(h, "ls"); strings.Contains(list, "only-one.md") {
		g.broken("the file agent one made is still there")
	}
	g.mountedUndo(h)
	g.note("%s undo tests of internal/history pass", os.Getenv("BONITO_GATE_UNDO_TESTS"))
	if len(g.failed) == 0 {
		g.note("2 agents over MCP and a person by CLI edit the same files; undo of one session keeps all 4 of the others' lines, removes its 3 changes and leaves the file with a dependency")
	}
}

// find is the first string under key, at any depth.
func find(v any, key string) string {
	switch v := v.(type) {
	case map[string]any:
		if s, ok := v[key].(string); ok && s != "" {
			return s
		}
		for _, child := range v {
			if s := find(child, key); s != "" {
				return s
			}
		}
	case []any:
		for _, child := range v {
			if s := find(child, key); s != "" {
				return s
			}
		}
	}
	return ""
}
