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

func TestMCPAutomaticDraftWithSuppliedToken(t *testing.T) {
	d := newDesk(t)
	d.ok("connect", "claude", "--yes")
	token := d.access("claude").Server.Token
	d.ok("connect", "codex", "--url", d.url, "--token", token, "--auto-draft", "--yes")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	in, input := io.Pipe()
	output, out := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- serveMCP(ctx, Env{Stdin: in, Stdout: out, Stderr: io.Discard, Getenv: d.getenv}, []string{"--agent", "codex"})
	}()
	client := sdk.NewClient(&sdk.Implementation{Name: "Test agent", Version: "1"}, nil)
	session, err := client.Connect(ctx, &sdk.IOTransport{Reader: output, Writer: input}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if _, err := session.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	drafts := d.owner.(api.Drafts)
	parent := d.access("codex").Server.Drive
	if list, err := drafts.Drafts(ctx, parent); err != nil || len(list) != 0 {
		t.Fatalf("tool discovery created a draft: %+v %v", list, err)
	}
	call := func(name string, args map[string]any) {
		t.Helper()
		result, err := session.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("%s: %+v %v", name, result, err)
		}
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
	session.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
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
