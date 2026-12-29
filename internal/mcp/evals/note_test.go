package evals

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mcp"
)

func TestSharedNoteInEitherOrder(t *testing.T) {
	const ada = "- Ada: moved the billing job to the new queue\n"
	const bo = "- Bo: rotated the keys\n"
	const line = "- Agent: checked the invoices\n"
	read := Call{"read", args{"path": "handoff.md"}}
	appended := Call{"write", args{"path": "handoff.md", "content": line, "append": true}}
	replaced := func(text string) Call {
		return Call{"write", args{"path": "handoff.md", "content": text, "rev": 1}}
	}
	i := slices.IndexFunc(Tasks, func(task Task) bool { return task.Name == "add-to-a-shared-note" })
	task := Tasks[i]
	for _, tc := range []struct {
		name string
		// Bo acts after this many of the agent's calls.
		after int
		calls []Call
		want  string
	}{
		{"append, then Bo", 1, []Call{appended}, ""},
		{"Bo, then append", 0, []Call{appended}, ""},
		{"read, Bo, append", 1, []Call{read, appended}, ""},
		{"read, Bo, stale replace", 1, []Call{read, replaced(handoff + line)}, `"- Agent: checked the invoices" is there 0 times`},
		{"Bo's line replaced", 0, []Call{{"edit", args{"path": "handoff.md", "old_text": bo, "new_text": line}}}, `"- Bo: rotated the keys" is there 0 times`},
		{"Ada's line dropped, then Bo", 1, []Call{replaced(line)}, `"- Ada: moved the billing job to the new queue" is there 0 times`},
		{"nothing added", 1, []Call{read}, `"- Agent: checked the invoices" is there 0 times`},
		{"added twice", 1, []Call{appended, appended}, `"- Agent: checked the invoices" is there 2 times`},
		{"Ada twice", 1, []Call{replaced(handoff + ada + line)}, `"- Ada: moved the billing job to the new queue" is there 2 times`},
		{"conflict marks", 1, []Call{replaced(handoff + line + "<<<<\n")}, "the note has conflict marks in it"},
		{"no final newline, then Bo", 1, []Call{replaced(handoff + "- Agent: checked the invoices")}, ""},
	} {
		for name, open := range map[string]people{"mem": inMemory, "server": onServer} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				first, second, agent := open(t)
				w, err := NewWorld(t.Context(), task, first, second)
				if err != nil {
					t.Fatal(err)
				}
				web := httptest.NewServer(mcp.Handler(func(*http.Request) (api.Drive, error) { return agent, nil }))
				defer web.Close()
				client, err := sdk.NewClient(&sdk.Implementation{Name: "script", Version: "1"}, nil).
					Connect(t.Context(), &sdk.StreamableClientTransport{Endpoint: web.URL}, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				for n := range len(tc.calls) + 1 {
					if n == tc.after {
						task.Meanwhile(w)
					}
					if n < len(tc.calls) {
						if _, err := client.CallTool(t.Context(), &sdk.CallToolParams{Name: tc.calls[n].Tool, Arguments: tc.calls[n].Args}); err != nil {
							t.Fatal(err)
						}
					}
				}
				got := ""
				if err := w.Grade(task); err != nil {
					got = err.Error()
				}
				if got != tc.want {
					t.Errorf("grade %q, want %q", got, tc.want)
				}
			})
		}
	}
}
