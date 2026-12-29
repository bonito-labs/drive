package mcp

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestAppendRace(t *testing.T) {
	for _, tc := range []struct{ name, other, row string }{
		{"different", "base\nother\n", "new"},
		{"identical", "base\nnew\n", "new\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := apitest.NewMem("test")
			d := m.Open(ada)
			put(t, d, "log", "base\n")
			a := connect(t, &racing{Drive: m.Open(bot), before: func() { put(t, d, "log", tc.other) }})
			a.ok("write", in{"append": true, "path": "log", "content": tc.row}, "log", "rev 3")
			want(t, content(t, d, "log"), tc.other+"new\n")
			a.refused("write", in{"path": "log", "content": "replace"}, "Read")
		})
	}
}

func TestAppendRefusesRewrittenFile(t *testing.T) {
	m := apitest.NewMem("test")
	d := m.Open(ada)
	put(t, d, "log", "old\n")
	a := connect(t, &racing{Drive: m.Open(bot), before: func() { put(t, d, "log", "replacement\n") }})
	a.refused("write", in{"append": true, "path": "log", "content": "new"}, "changed")
	want(t, content(t, d, "log"), "replacement\n")
}

func TestAppendRefusesReusedPath(t *testing.T) {
	m := apitest.NewMem("test")
	d := m.Open(ada)
	start := put(t, d, "log", "old\n")
	a := connect(t, &racing{Drive: m.Open(bot), before: func() {
		_, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMove, Path: "log", To: "away", Base: start.Rev}}})
		if err != nil {
			t.Error(err)
			return
		}
		put(t, d, "log", "old\n")
	}})
	a.refused("write", in{"append": true, "path": "log", "content": "new"})
	want(t, content(t, d, "log"), "old\n")
	want(t, content(t, d, "away"), "old\n")
}

func TestAppendUnconfirmed(t *testing.T) {
	for _, tc := range []struct {
		code     api.Code
		attempts int
	}{
		{api.CodeUnavailable, 2},
		{api.CodeInternal, 1},
	} {
		t.Run(string(tc.code), func(t *testing.T) {
			m := apitest.NewMem("test")
			d := m.Open(ada)
			put(t, d, "log", "start\n")
			link := &lostCommitAnswer{Drive: m.Open(bot), reply: api.Errorf(tc.code, "The server could not do that. Try again, or check the server log.")}
			a := connect(t, link)
			got := a.refused("write", in{"path": "log", "content": "done", "append": true}, "Do not resend", "history", "may still arrive", `session "me"`, "prev_rev 1", "File ID")
			if strings.Contains(got, "Try again") {
				t.Fatal(got)
			}
			want(t, link.attempts, tc.attempts)
			want(t, content(t, d, "log"), "start\ndone\n")
			a.ok("history", in{"session": "me"}, "log", "seq 2")
		})
	}
}

func TestAppendUnconfirmedRecovery(t *testing.T) {
	m := apitest.NewMem("test")
	adaDrive := m.Open(ada)
	base := strings.Repeat("row,ok\n", (300<<10)/7)
	seed := put(t, adaDrive, "log.csv", base)
	link := &lostCommitAnswer{Drive: m.Open(bot), reply: api.Errorf(api.CodeInternal, "lost reply")}
	a := connect(t, link)

	got := a.refused("write", in{"path": "log.csv", "content": "agent,done", "append": true, "message": "batch-mcp"},
		"Do not resend", "may still arrive", seed.ID, "prev_rev 1", `session "me"`, "read", "File ID", "file_id")
	if !strings.Contains(got, fmt.Sprintf("offset %d", len(base))) {
		t.Fatalf("expected offset %d in %q", len(base), got)
	}

	// Another writer moves the original file and reuses the path with identical trailing text.
	if _, err := adaDrive.Commit(t.Context(), api.CommitRequest{
		Key: api.NewKey(),
		Ops: []api.Op{{Kind: api.OpMove, Path: "log.csv", To: "archived.csv", Base: 2}},
	}); err != nil {
		t.Fatal(err)
	}
	put(t, adaDrive, "log.csv", base+"agent,done\n")

	// Session-wide history finds our commit (even after the path was moved and reused).
	a.ok("history", in{"session": "me"}, "log.csv", "rev 2", "was rev 1", "batch-mcp")
	// Reading the reused path shows a different File ID (and lacks rev 2).
	reused := a.ok("read", in{"path": "log.csv", "offset": len(base)}, "agent,done\n")
	if strings.Contains(reused, seed.ID) {
		t.Fatalf("reused path should not share original file ID %s: %s", seed.ID, reused)
	}
	// Recovery by ID reads the exact append even though the name was reused.
	a.ok("read", in{"file_id": seed.ID, "rev": 2, "offset": len(base)}, "archived.csv", "File ID "+seed.ID, "agent,done\n")
	// Drive-wide history without path or session locates the moved file, and read verifies File ID + bytes.
	a.ok("history", in{}, "moved log.csv to archived.csv, rev 3, was rev 2")
	a.ok("read", in{"path": "archived.csv", "rev": 2, "offset": len(base)}, "File ID "+seed.ID, "agent,done\n")
}

func TestAppendOptions(t *testing.T) {
	m := apitest.NewMem("test")
	d := m.Open(ada)
	put(t, d, "log", "seed\n")
	a := connect(t, drafted{m.Open(bot)})
	a.refused("write", in{"path": "log", "content": "new", "append": true, "rev": 1}, "without rev")
	a.refused("write", in{"path": "log", "content": "YWJj", "append": true, "base64": true}, "base64")
	a.ok("write", in{"path": "log", "content": "new", "append": true}, draftNote)
	b := connect(t, ruled{m.Open(bot)})
	b.refused("write", in{"path": "log", "content": "other", "append": true}, "Do not try another way")
	want(t, content(t, d, "log"), "seed\nnew\n")
}

func TestConcurrentAgentAppends(t *testing.T) {
	d, agents := eachOwnProcess(t, 4)
	for _, tc := range []struct{ path, header, format string }{
		{"log.jsonl", "", "{\"writer\":\"%s\",\"n\":%d,\"event\":\"step done\"}\n"},
		{"table.csv", "writer,n,note\n", "%s,%d,checked\n"},
		{"list.md", "# Findings\n\n", "- %s item %d: looks fine\n"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			seed := tc.header + fmt.Sprintf(tc.format, "seed", 0)
			put(t, d, tc.path, seed)
			const rows = 25
			type row struct{ agent, number int }
			expected := make(map[string]row)
			for i := range agents {
				for n := range rows {
					expected[fmt.Sprintf(tc.format, string('A'+rune(i)), n)] = row{i, n}
				}
			}
			var wg sync.WaitGroup
			for i, a := range agents {
				wg.Go(func() {
					for n := range rows {
						line := fmt.Sprintf(tc.format, string('A'+rune(i)), n)
						args := in{"append": true, "path": tc.path, "content": line}
						result, err := a.CallTool(t.Context(), &sdk.CallToolParams{Name: "write", Arguments: args})
						if err != nil || result.IsError {
							t.Errorf("agent %d row %d: %v, %v", i, n, result, err)
							return
						}
					}
				})
			}
			wg.Wait()
			body, ok := strings.CutPrefix(content(t, d, tc.path), seed)
			if !ok {
				t.Fatal("header or seed changed")
			}
			next := make([]int, len(agents))
			for line := range strings.Lines(body) {
				r, ok := expected[line]
				if !ok || r.number != next[r.agent] {
					t.Fatalf("unexpected or out-of-order row %q", line)
				}
				next[r.agent]++
				delete(expected, line)
			}
			if len(expected) != 0 {
				t.Fatalf("missing %d rows", len(expected))
			}
		})
	}
	page, err := d.List(t.Context(), api.ListOptions{})
	if err != nil || len(page.Entries) != 3 {
		t.Fatalf("expected three files and no conflict copies: %d files, %v", len(page.Entries), err)
	}
}
