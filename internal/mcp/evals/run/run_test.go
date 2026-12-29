//go:build unix

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain also stands in for claude: it does the work of one task in the folder
// it is started in, and tells of it as claude does.
func TestMain(m *testing.M) {
	if slices.Contains(os.Args, "--strict-mcp-config") {
		fakeClaude(os.Args[len(os.Args)-1])
		return
	}
	os.Exit(m.Run())
}

func say(v any) { json.NewEncoder(os.Stdout).Encode(v) }

func call(id, name, path, answer string, failed bool) {
	say(map[string]any{"type": "assistant", "message": map[string]any{"model": "fake-1", "content": []any{
		map[string]any{"type": "tool_use", "id": id, "name": name, "input": map[string]any{"file_path": path}}}}})
	say(map[string]any{"type": "user", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": id, "content": answer, "is_error": failed}}}})
}

func fakeClaude(prompt string) {
	switch {
	case strings.Contains(prompt, "release.md"):
		call("1", "Read", "release.md", "status: ready", false)
		// The other person acts while the next turn is being thought about.
		for range 500 {
			text, _ := os.ReadFile("release.md")
			if strings.Contains(string(text), "blocked") {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		text, _ := os.ReadFile("release.md")
		call("2", "Bash", "cat release.md", string(text), false)
		if !strings.Contains(string(text), "blocked") {
			os.WriteFile("release.md", []byte("# Release 4\nstatus: shipped\n"), 0o644)
		}
	case strings.Contains(prompt, "folder per year"):
		for _, name := range []string{"2024-tax return.pdf", "2024-notes.md", "2025-größe.txt", "2026-plan.md"} {
			os.MkdirAll("archive/"+name[:4], 0o755)
			os.Rename("inbox/"+name, "archive/"+name[:4]+"/"+name)
		}
		call("1", "Bash", "inbox", "", false)
	case strings.Contains(prompt, "staging worker"):
		call("1", "Read", "deploy.yaml", "bonito_0123456789abcdefghij refused", true)
		text, _ := os.ReadFile("deploy.yaml")
		os.WriteFile("deploy.yaml", []byte(strings.Replace(string(text), "replicas: 2", "replicas: 4", 1)), 0o644)
	}
	say(map[string]any{"type": "result", "subtype": "success", "num_turns": 3, "total_cost_usd": 0.5,
		"usage": map[string]any{"input_tokens": 1, "cache_creation_input_tokens": 2, "cache_read_input_tokens": 3, "output_tokens": 4}})
}

func TestARunOnAPlainFolder(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", t.TempDir())
	keep := t.TempDir()
	out := filepath.Join(keep, "results.jsonl")
	tasks, err := pick([]string{"someone-changed-it-first", "one-of-four-places", "sort-into-folders"}, "files")
	if err != nil {
		t.Fatal(err)
	}
	c := config{agent: "claude", way: "files", model: "fake", program: self, keep: keep, runs: 1, parallel: 2, timeout: time.Minute}
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var said strings.Builder
	if err := runAll(t.Context(), c, tasks, f, &said); err != nil {
		t.Fatal(err)
	}
	if strings.Count(said.String(), "answered by fake-1") != 3 {
		t.Error("the model that answered is not told:", said.String())
	}
	results, err := readResults(out)
	if err != nil || len(results) != 3 {
		t.Fatal(results, err)
	}
	for _, r := range results {
		switch r.Task {
		case "sort-into-folders":
			if !r.OK {
				t.Errorf("%+v", r)
			}
		case "someone-changed-it-first":
			if !r.OK || !r.Meanwhile || len(r.Calls) != 2 {
				t.Errorf("%+v", r)
			}
		case "one-of-four-places":
			// The first of the four places is the wrong one.
			if r.OK || !strings.Contains(r.Why, "deploy.yaml line") || r.Turns != 3 || r.Input != 3 || r.Cached != 3 || r.Output != 4 {
				t.Errorf("%+v", r)
			}
			if len(r.Calls) != 1 || !r.Calls[0].Error || r.Calls[0].Answer != "[token] refused" {
				t.Errorf("%+v", r.Calls)
			}
		}
	}
	kept, _ := filepath.Glob(filepath.Join(keep, "*.jsonl"))
	for _, path := range kept {
		if text, _ := os.ReadFile(path); strings.Contains(string(text), "bonito_0123") {
			t.Errorf("%s holds a token", path)
		}
	}
	if left, _ := os.ReadDir(os.TempDir()); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestTimeLimitEndsTheWholeGroup(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "slow")
	os.WriteFile(program, []byte("#!/bin/sh\nsleep 60 &\necho $! >"+dir+"/child\nwait\n"), 0o755)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	began := time.Now()
	runAgent(ctx, job{agent: "codex", program: program, way: "files", work: dir, tmp: dir}, nil, func(toolUse, string) {})
	if d := time.Since(began); d > 30*time.Second {
		t.Fatalf("it took %s", d)
	}
	var pid int
	text, _ := os.ReadFile(filepath.Join(dir, "child"))
	fmt.Sscan(string(text), &pid)
	for range 200 {
		if !running(pid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("process %d is still running", pid)
}

func TestNoTokenInTheCommandLine(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		for _, way := range []string{"mcp", "mount", "files"} {
			j := job{agent: agent, way: way, program: agent, work: "/w", settings: t.TempDir(), url: "http://127.0.0.1:1/mcp", token: "secret-token", prompt: "p"}
			argv, err := command(j)
			if err != nil {
				t.Fatal(err)
			}
			line := strings.Join(argv, " ")
			files, _ := filepath.Glob(filepath.Join(j.settings, "*"))
			for _, f := range files {
				text, _ := os.ReadFile(f)
				line += string(text)
			}
			if strings.Contains(line, "secret-token") {
				t.Errorf("%s %s: %s", agent, way, line)
			}
			if has := strings.Contains(line, j.url); has != (way == "mcp") {
				t.Errorf("%s %s: offers the server: %v", agent, way, has)
			}
			env := strings.Join(environment(j), "\n")
			if has := strings.Contains(env, "secret-token"); has != (way == "mcp") {
				t.Errorf("%s %s: token in the environment: %v", agent, way, has)
			}
		}
	}
}

func TestCodexEvents(t *testing.T) {
	got := &transcript{}
	var inputs []string
	p := parser{t: got, done: func(_ toolUse, in string) { inputs = append(inputs, in) }}
	for _, line := range []string{
		`{"type":"item.completed","item":{"type":"mcp_tool_call","tool":"read","arguments":{"path":"a.md"},"result":{"content":[{"type":"text","text":"ok"}]},"status":"completed"}}`,
		`{"type":"item.completed","item":{"type":"mcp_tool_call","tool":"edit","arguments":{},"error":{"message":"it changed"},"status":"failed"}}`,
		`{"type":"item.completed","item":{"type":"command_execution","command":"cat a.md","aggregated_output":"no","exit_code":1,"status":"completed"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":10,"cached_input_tokens":4,"output_tokens":2}}`,
	} {
		p.codex([]byte(line))
	}
	want := []toolUse{{Name: "read"}, {Name: "edit", Error: true, Answer: "it changed"}, {Name: "shell", Error: true, Answer: "no"}}
	if !slices.Equal(got.calls, want) || got.input != 6 || got.cached != 4 || got.output != 2 || got.failure != "" || !strings.Contains(inputs[0], "a.md") {
		t.Errorf("%+v %v", got, inputs)
	}
}

func TestSummary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.jsonl")
	var lines []string
	for _, r := range []result{
		{Agent: "claude", Way: "mcp", Task: "a", OK: true, Turns: 2, Seconds: 10},
		{Agent: "claude", Way: "mcp", Task: "a", Turns: 4, Seconds: 30, Calls: []toolUse{{Name: "edit", Error: true}}},
		{Agent: "codex", Way: "mcp", Task: "a", Blocked: true},
	} {
		line, _ := json.Marshal(r)
		lines = append(lines, string(line))
	}
	os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
	var out strings.Builder
	if err := summarize(path, &out); err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(strings.Split(out.String(), "\n")[1])
	if !slices.Equal(fields, []string{"claude", "mcp", "a", "1/2", "3", "1", "-", "-", "-", "20", "1", "0.00"}) || !strings.Contains(out.String(), "1 runs stopped") {
		t.Error(out.String())
	}
}

func TestALimitStopsTheRun(t *testing.T) {
	for _, said := range []string{
		"success You've hit your limit · resets 3pm",
		"success You've hit your session limit · resets 3pm",
		"success You've hit your weekly limit · resets Mon",
		"success You've hit your Opus limit",
		"success You've hit your monthly spend limit.",
		"You’ve hit your usage limit. Try again at Dec 28th.",
		"success Not logged in · Please run /login",
	} {
		if !unavailable(said) {
			t.Errorf("not seen as a limit: %s", said)
		}
	}
	for _, said := range []string{"error_max_turns", "exit status 1", "success You hit a file that is over its size limit"} {
		if unavailable(said) {
			t.Errorf("seen as a limit: %s", said)
		}
	}
}

func running(pid int) bool { return pid > 0 && syscall.Kill(pid, 0) == nil }
