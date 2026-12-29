package evals

import (
	"net/http"
	"net/http/httptest"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mcp"
	"github.com/bonito-labs/drive/internal/server"
)

// people gives one drive as Ada, Bo and an agent of Ada's have it.
type people func(t *testing.T) (ada, bo, agent api.Drive)

func inMemory(t *testing.T) (ada, bo, agent api.Drive) {
	m := apitest.NewMem("team")
	open := func(a api.Actor) api.Drive { return m.Open(apitest.Grant{Actor: a}) }
	return open(api.Actor{User: "u1", Name: "Ada"}), open(api.Actor{User: "u2", Name: "Bo"}),
		open(api.Actor{User: "u1", Name: "Ada", Label: "Agent", Kind: api.AgentToken})
}

func onServer(t *testing.T) (ada, bo, agent api.Drive) {
	s, err := server.New(server.Config{Data: t.TempDir(), Name: "eval"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ctx := t.Context()
	must := func(err error) {
		if err != nil {
			t.Helper()
			t.Fatal(err)
		}
	}
	made, err := s.Store.Setup(ctx, "Ada", "laptop")
	must(err)
	owner, err := s.Account(made.Secret)
	must(err)
	info, err := owner.CreateDrive(ctx, "team")
	must(err)
	open := func(label string) api.Drive {
		token, err := owner.CreateToken(ctx, api.TokenRequest{Label: label, Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Write: true}}})
		must(err)
		a, err := s.Account(token.Secret)
		must(err)
		d, err := a.Open(ctx, info.ID)
		must(err)
		return d
	}
	ada, err = owner.Open(ctx, info.ID)
	must(err)
	return ada, open("Bo"), open("Agent")
}

func TestScriptsSolveTheTasks(t *testing.T) {
	for name, open := range map[string]people{"mem": inMemory, "server": onServer} {
		for _, task := range Tasks {
			t.Run(name+"/"+task.Name, func(t *testing.T) { solve(t, task, open) })
		}
	}
}

func solve(t *testing.T, task Task, open people) {
	ada, bo, agent := open(t)
	w, err := NewWorld(t.Context(), task, ada, bo)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Grade(task); err == nil {
		t.Fatal("the check passes before anything is done")
	}
	agent = w.Watch(task, agent)
	web := httptest.NewServer(mcp.Handler(func(*http.Request) (api.Drive, error) { return agent, nil }))
	defer web.Close()
	client, err := sdk.NewClient(&sdk.Implementation{Name: "script", Version: "1"}, nil).
		Connect(t.Context(), &sdk.StreamableClientTransport{Endpoint: web.URL}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for _, c := range task.Script {
		r, err := client.CallTool(t.Context(), &sdk.CallToolParams{Name: c.Tool, Arguments: c.Args})
		if err != nil {
			t.Fatal(err)
		}
		for _, part := range r.Content {
			if text, ok := part.(*sdk.TextContent); ok {
				t.Logf("%s: %s", c.Tool, short(text.Text))
			}
		}
	}
	if err := w.Grade(task); err != nil {
		t.Error(err)
	}
}
