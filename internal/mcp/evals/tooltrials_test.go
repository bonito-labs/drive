package evals

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mcp"
)

type trial struct {
	Tool, Task, Oracle string
	Seed               []struct {
		Path, Content string
		Delete        bool
	}
	Calls []trialCall
	Files map[string]string
}

type trialCall struct {
	Actor, Name              string
	Args                     map[string]any
	Contains, Excludes, Rows []string
	Bytes                    *string
	Error                    bool
	// A missing commit means that the call must leave the drive unchanged.
	Commit []struct {
		Kind       api.OpKind
		Path, From string
		Content    *string
	}
}

func trialClient(t *testing.T, d api.Drive, name string) *sdk.ClientSession {
	t.Helper()
	web := httptest.NewServer(mcp.Handler(func(*http.Request) (api.Drive, error) { return d, nil }))
	t.Cleanup(web.Close)
	client, err := sdk.NewClient(&sdk.Implementation{Name: name, Version: "1"}, nil).
		Connect(t.Context(), &sdk.StreamableClientTransport{Endpoint: web.URL, HTTPClient: web.Client(), MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

// TestToolTrials covers every tool on a writable, non-draft drive. Count
// tools/call only. Setup and grading use the owner's independent connection.
func TestToolTrials(t *testing.T) {
	_, _, agent := onServer(t)
	client := trialClient(t, agent, "inventory")
	list, err := client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	sizes := map[string]int{}
	var schema bytes.Buffer
	enc := json.NewEncoder(&schema) // one newline per tool, as in TestToolsAreSmall
	for _, tool := range list.Tools {
		before := schema.Len()
		names = append(names, tool.Name)
		if err := enc.Encode(tool); err != nil {
			t.Fatal(err)
		}
		sizes[tool.Name] = schema.Len() - before
	}
	slices.Sort(names)
	t.Logf("tools=%d schema_bytes=%d instruction_bytes=%d", len(names), schema.Len(), len(client.InitializeResult().Instructions))
	if len(sizes) != 12 || len(names) != 12 || schema.Len() > 8448 || list.NextCursor != "" {
		t.Fatalf("unexpected inventory or size: %v, %d bytes", names, schema.Len())
	}

	total := callCounts{byTool: map[string]int{}}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			data, err := os.ReadFile("testdata/tooltrials/" + name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var task trial
			dec := json.NewDecoder(bytes.NewReader(data))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&task); err != nil {
				t.Fatal(err)
			}
			if !json.Valid(data) || task.Tool != name || task.Task == "" || task.Oracle == "" || len(task.Calls) == 0 || task.Files == nil {
				t.Fatal("incomplete task")
			}
			calls := callCounts{byTool: total.byTool}
			defer func() {
				t.Logf("%s primary=%d other=%d total=%d", name, calls.primary, calls.other, calls.primary+calls.other)
				total.primary += calls.primary
				total.other += calls.other
			}()
			task.run(t, &calls)
		})
	}
	for _, name := range names {
		t.Logf("tool=%s calls=%d schema_bytes=%d", name, total.byTool[name], sizes[name])
	}
	t.Logf("primary=%d other=%d total=%d", total.primary, total.other, total.primary+total.other)
}

type callCounts struct {
	primary, other int
	byTool         map[string]int
}

func (task trial) run(t *testing.T, count *callCounts) {
	owner, bo, agent := onServer(t)
	w := &World{Ctx: t.Context(), Ada: owner, Bo: bo}
	versions := make([]api.Entry, len(task.Seed))
	for i, step := range task.Seed {
		if step.Delete {
			w.remove(owner, step.Path)
		} else {
			w.put(owner, "", step.Path, step.Content)
			versions[i] = statEntry(t, owner, step.Path)
		}
		if w.err != nil {
			t.Fatal(w.err)
		}
	}
	clients := map[string]*sdk.ClientSession{"": trialClient(t, agent, "primary")}
	var replies [][]string
	used := false
	state := newTrialState(t, w)
	for i, step := range task.Calls {
		client := clients[step.Actor]
		if client == nil {
			if step.Actor != "other" {
				t.Fatalf("unknown actor %q", step.Actor)
			}
			client = trialClient(t, bo, "other")
			clients[step.Actor] = client
		}
		resolveArgs(t, step.Args, replies)
		count.byTool[step.Name]++
		if step.Actor == "other" {
			count.other++
		} else {
			count.primary++
			used = used || step.Name == task.Tool
		}
		result, err := client.CallTool(t.Context(), &sdk.CallToolParams{Name: step.Name, Arguments: step.Args})
		if err != nil {
			t.Fatalf("call %d %s: %v", i+1, step.Name, err)
		}
		var parts []string
		for _, part := range result.Content {
			text, ok := part.(*sdk.TextContent)
			if !ok {
				t.Fatalf("call %d unexpected content %T", i+1, part)
			}
			parts = append(parts, text.Text)
		}
		reply := strings.Join(parts, "\n")
		if result.IsError != step.Error || len(parts) == 0 {
			t.Fatalf("call %d %s isError=%t: %s", i+1, step.Name, result.IsError, reply)
		}
		for _, s := range step.Contains {
			if !strings.Contains(reply, s) {
				t.Errorf("call %d missing %q: %s", i+1, s, reply)
			}
		}
		for _, s := range step.Excludes {
			if strings.Contains(reply, s) {
				t.Errorf("call %d unexpected %q: %s", i+1, s, reply)
			}
		}
		state.checkReply(t, step, parts)
		state.checkCommit(t, step)
		replies = append(replies, parts)
	}
	if !used {
		t.Fatalf("no primary %s call", task.Tool)
	}
	var paths []string
	for p, content := range task.Files {
		paths = append(paths, p)
		w.exact(p, content)
	}
	w.only(paths...)
	if w.err != nil {
		t.Fatal(w.err)
	}
	// Include prior versions, even for deleted or renamed files.
	for i, step := range task.Seed {
		if step.Delete {
			continue
		}
		v := versions[i]
		e, data, err := api.ReadFile(t.Context(), owner, v.ID, v.Rev, api.MaxInline)
		if err != nil || e.ID != v.ID || e.Rev != v.Rev || string(data) != step.Content {
			t.Fatalf("lost %s rev %d: %q, %v", step.Path, v.Rev, data, err)
		}
	}
}

var readHeader = regexp.MustCompile(`^.+?, rev ([0-9]+), [^\n]*?File ID ([^.]+)\.`)
var trashID = regexp.MustCompile(`\. Restore ID ([^ .]+)\.$`)

type previewArgs struct {
	Seqs   []int64
	Review string
	Apply  bool
}

func previewOf(t *testing.T, header string) previewArgs {
	t.Helper()
	for line := range strings.SplitSeq(header, "\n") {
		if strings.HasPrefix(line, "{") {
			var preview previewArgs
			if err := json.Unmarshal([]byte(line), &preview); err != nil {
				t.Fatal(err)
			}
			if !preview.Apply || len(preview.Seqs) == 0 || preview.Review == "" {
				t.Fatal("incomplete undo preview")
			}
			return preview
		}
	}
	t.Fatal("missing undo preview")
	return previewArgs{}
}

// Only bind values visible to the MCP client. In particular, never substitute
// the ID from a fixture or from the owner's grading connection.
func resolveArgs(t *testing.T, v any, replies [][]string) any {
	t.Helper()
	switch val := v.(type) {
	case map[string]any:
		for k, x := range val {
			val[k] = resolveArgs(t, x, replies)
		}
	case []any:
		for k, x := range val {
			val[k] = resolveArgs(t, x, replies)
		}
	case string:
		if !strings.HasPrefix(val, "$") {
			return val
		}
		n, field, _ := strings.Cut(val[1:], ".")
		i, err := strconv.Atoi(n)
		if err != nil || i < 1 || i > len(replies) {
			t.Fatalf("bad reference %q", val)
		}
		header := replies[i-1][0]
		if path, ok := strings.CutPrefix(field, "trash:"); ok {
			id := ""
			for line := range strings.SplitSeq(header, "\n") {
				if strings.HasPrefix(line, path+"  deleted by ") {
					m := trashID.FindStringSubmatch(line)
					if id != "" || m == nil {
						t.Fatalf("ambiguous or missing restore id for %s", path)
					}
					id = m[1]
				}
			}
			if id != "" {
				return id
			}
		}
		switch field {
		case "file_id", "rev":
			if m := readHeader.FindStringSubmatch(header); m != nil {
				if field == "file_id" {
					return m[2]
				}
				rev, err := strconv.ParseInt(m[1], 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				return rev
			}
		case "review":
			return previewOf(t, header).Review
		case "seqs":
			return previewOf(t, header).Seqs
		}
		t.Fatalf("unresolved %q", val)
	}
	return v
}
