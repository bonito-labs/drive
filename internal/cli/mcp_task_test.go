package cli

import (
	"context"
	"io"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bonito-labs/drive/internal/api"
)

func TestMCPAutomaticDraft(t *testing.T) {
	d := newDesk(t)
	d.at("team", "launch/keep.md", "original")
	d.fails("needs write access", "connect", "claude", "--read-only", "--auto-draft", "--yes")
	d.ok("connect", "claude", "--folder", "launch", "--auto-draft", "--yes")
	d.ok("connect", "claude", "--yes")
	access := d.access("claude")
	if !access.AutoDraft {
		t.Fatal("reconnecting cleared automatic drafts")
	}
	drafts := d.owner.(api.Drafts)
	all := func() []api.Draft {
		t.Helper()
		list, err := drafts.Drafts(t.Context(), access.Server.Drive)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	if r := bonito(d.vars, "", "mcp", "--agent", "claude"); r.status != 0 || len(all()) != 0 {
		t.Fatalf("starting MCP created a draft: %+v", r)
	}
	d.vars["BONITO_SESSION"] = "the-same-client"
	for range 2 {
		got := d.ask("claude", "write", map[string]any{"path": "launch/plan.md", "content": "proposal"})
		if !strings.Contains(got, "This is a draft") {
			t.Fatal(got)
		}
	}
	if list := all(); len(list) != 2 || list[0].ID == list[1].ID {
		t.Fatalf("expected two independent tasks: %+v", list)
	}
	for _, draft := range all() {
		if draft.Folder != "launch" || draft.Changes != 1 {
			t.Fatalf("wrong scope or changes: %+v", draft)
		}
		d.reads(draft.ID, "launch/plan.md", "proposal")
	}
	d.fails("plan.md", "cat", "launch/plan.md")
	d.ok("connect", "claude", "--auto-draft=false", "--yes")
	d.saved("claude", "launch/live.md")
	d.reads("team", "launch/live.md", "x")
}

// mcpTools keeps one stdio session open across tool calls, as a client does.
func (d *desk) mcpTools(agent string) (call func(string, map[string]any) string, closeSession func()) {
	t := d.t
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	in, input := io.Pipe()
	output, out := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- serveMCP(ctx, Env{Stdin: in, Stdout: out, Stderr: io.Discard, Getenv: d.getenv}, []string{"--agent", agent})
	}()
	client := sdk.NewClient(&sdk.Implementation{Name: agent, Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdk.IOTransport{Reader: output, Writer: input}, nil)
	if err != nil {
		t.Fatal(err)
	}
	closeSession = func() {
		t.Helper()
		defer cancel()
		session.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if _, err := session.ListTools(ctx, nil); err != nil {
		closeSession()
		t.Fatal(err)
	}
	call = func(name string, args map[string]any) string {
		t.Helper()
		result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("%s: %+v %v", name, result, err)
		}
		var text strings.Builder
		for _, part := range result.Content {
			if c, ok := part.(*sdk.TextContent); ok {
				text.WriteString(c.Text)
			}
		}
		return text.String()
	}
	return call, closeSession
}

func TestMCPAutomaticDraftWithSuppliedToken(t *testing.T) {
	d := newDesk(t)
	d.ok("connect", "claude", "--yes")
	token := d.access("claude").Server.Token
	d.ok("connect", "codex", "--url", d.url, "--token", token, "--auto-draft", "--yes")
	ctx := t.Context()
	call, closeSession := d.mcpTools("codex")
	defer closeSession()
	drafts := d.owner.(api.Drafts)
	parent := d.access("codex").Server.Drive
	if list, err := drafts.Drafts(ctx, parent); err != nil || len(list) != 0 {
		t.Fatalf("tool discovery created a draft: %+v %v", list, err)
	}
	call("write", map[string]any{"path": "pricing.md", "content": "proposal"})
	call("review_draft", map[string]any{})
	list, err := drafts.Drafts(ctx, parent)
	if err != nil || len(list) != 1 || list[0].Changes != 1 {
		t.Fatalf("expected one draft: %+v %v", list, err)
	}
	call("ask_review", map[string]any{"seq": list[0].Seq, "round": list[0].Round})
	if review, err := drafts.ReviewDraft(ctx, list[0].ID); err != nil || review.Asked == nil {
		t.Fatalf("review request missing: %+v %v", review, err)
	}
}

// Follow the README with two separate credentials and no shared chat context.
func TestQuickstartAgentHandoff(t *testing.T) {
	d := newDesk(t)
	d.ok("mkdir", "handoff")
	d.ok("connect", "claude", "--folder", "handoff", "--yes")
	d.ok("connect", "codex", "--folder", "handoff", "--yes")
	if d.access("claude").TokenID == d.access("codex").TokenID {
		t.Fatal("both agents received the same credential")
	}

	const ideas = "handoff/ideas.md"
	const plan = "handoff/plan.md"
	if got := d.ask("claude", "write", map[string]any{
		"path": ideas, "content": "Build a birdhouse\nPlant herbs\nMake bread\n",
	}); !strings.Contains(got, "Created "+ideas) {
		t.Fatal(got)
	}
	d.ok("disconnect", "claude", "--yes")

	const content = "# Build a birdhouse\n1. Cut the panels\n2. Assemble the box\n3. Hang it\n"
	func() {
		call, closeSession := d.mcpTools("codex")
		defer closeSession()
		read := call("read", map[string]any{"path": ideas})
		if !strings.Contains(read, "Build a birdhouse") {
			t.Fatalf("second agent could not read the first agent's work: %s", read)
		}
		call("write", map[string]any{"path": plan, "content": content})
	}()

	if got := d.ok("cat", plan).out; got != content {
		t.Fatalf("owner sees %q", got)
	}
	history := d.ok("history").out
	for path, label := range map[string]string{ideas: "Claude Code", plan: "Codex CLI"} {
		entry, err := d.drive.Stat(t.Context(), path)
		if err != nil || entry.Actor.Kind != api.AgentToken || entry.Actor.Label != label {
			t.Fatalf("wrong author for %s: %+v (%v)", path, entry.Actor, err)
		}
		if !strings.Contains(history, label) || !strings.Contains(history, path) {
			t.Fatalf("missing %s or %s in history: %s", label, path, history)
		}
	}
	d.exits(0, "same      "+ideas, "history", "--inputs", plan)
	d.at("team", ideas, "Plant herbs instead\n")
	if stale := d.ok("history", "--stale").out; !strings.Contains(stale, plan) || !strings.Contains(stale, "changed   "+ideas) {
		t.Fatalf("owner cannot see why the plan needs another look: %s", stale)
	}
}

func TestMCPAutomaticDraftInAgentShell(t *testing.T) {
	d := newDesk(t)
	d.ok("connect", "claude", "--auto-draft", "--yes")
	d.vars["CLAUDECODE"] = "1"
	// Without --agent, the shell still identifies this as Claude.
	got := d.ask("", "write", map[string]any{"path": "brief.md", "content": "proposal"})
	if !strings.Contains(got, "This is a draft") {
		t.Fatal(got)
	}
	delete(d.vars, "CLAUDECODE")
	d.fails("brief.md", "cat", "brief.md")
}

func TestMCPAutomaticDraftReadOnlyTask(t *testing.T) {
	d := newDesk(t)
	d.at("team", "pricing.md", "original")
	d.ok("connect", "claude", "--auto-draft", "--yes")
	got := d.ask("claude", "read", map[string]any{"path": "pricing.md"})
	if !strings.Contains(got, "original") {
		t.Fatal(got)
	}
	list, err := d.owner.(api.Drafts).Drafts(t.Context(), d.access("claude").Server.Drive)
	if err != nil {
		t.Fatal(err)
	}
	for _, draft := range list {
		if draft.Dropped == nil {
			t.Fatalf("read-only task left an open draft: %+v", draft)
		}
	}
}

func TestMCPTaskReconnect(t *testing.T) {
	d := newDesk(t)
	ctx := t.Context()
	info, err := d.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	task := &mcpTask{name: "My task"}
	for range 2 {
		if _, err := task.open(ctx, d.owner, info.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := task.open(ctx, d.owner, "another"); err == nil {
		t.Fatal("switched parent")
	}
	if err := d.owner.(api.Drafts).DropDraft(ctx, task.id); err != nil {
		t.Fatal(err)
	}
	if _, err := task.open(ctx, d.owner, info.ID); err == nil {
		t.Fatal("fell back to another drive after drop")
	}
}
