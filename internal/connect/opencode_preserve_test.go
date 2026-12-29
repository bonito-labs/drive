package connect

import "testing"

func TestOpenCodeServersName(t *testing.T) {
	c := client(t, "opencode")
	s := Server{Name: "bonito", Command: "Paper.exe", Args: []string{"blue"}}
	const start = "{\r\n  \"mcp\": { /* shelf */\r\n" +
		`    "servers": {"type":"local","command":["Notes.exe"]}, // keep notes` + "\r\n"
	const end = "  }\r\n}\r\n"
	for _, tc := range []struct {
		name, before, want string
	}{
		{
			"flat",
			`{"mcp":{"servers":{"type":"local","command":["Notes.exe"]}}}`,
			`{"mcp":{"servers":{"type":"local","command":["Notes.exe"]},"bonito":{"type":"local","command":["Paper.exe","blue"]}}}`,
		},
		{
			"flat-sibling",
			`{"mcp":{"archive":{"type":"local","command":["Archive.exe"]},"servers":{"type":"local","command":["Notes.exe"]}}}`,
			`{"mcp":{"archive":{"type":"local","command":["Archive.exe"]},"servers":{"type":"local","command":["Notes.exe"]},"bonito":{"type":"local","command":["Paper.exe","blue"]}}}`,
		},
		{
			"flat-jsonc",
			start + end,
			start + "    \"bonito\": {\r\n      \"type\": \"local\",\r\n      \"command\": [\"Paper.exe\", \"blue\"]\r\n    },\r\n" + end,
		},
		{
			"flat-toggle",
			`{"mcp":{"servers":{"enabled":false}}}`,
			`{"mcp":{"servers":{"enabled":false},"bonito":{"type":"local","command":["Paper.exe","blue"]}}}`,
		},
		{
			"toggle-sibling",
			`{"mcp":{"sentry":{"enabled":false}}}`,
			`{"mcp":{"sentry":{"enabled":false},"bonito":{"type":"local","command":["Paper.exe","blue"]}}}`,
		},
		{
			"nested-enabled",
			`{"mcp":{"servers":{"enabled":{"type":"local","command":["Notes.exe"]}}}}`,
			`{"mcp":{"servers":{"enabled":{"type":"local","command":["Notes.exe"]},"bonito":{"type":"local","command":["Paper.exe","blue"]}}}}`,
		},
		{
			"nested-type",
			`{"mcp":{"servers":{"type":{"type":"local","command":["Notes.exe"]}}}}`,
			`{"mcp":{"servers":{"type":{"type":"local","command":["Notes.exe"]},"bonito":{"type":"local","command":["Paper.exe","blue"]}}}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := machine(t)
			m.OS = "windows"
			path := c.files(m)[0]
			put(t, path, tc.before)
			before := tree(t, m)
			connect(t, c, m, s, false)
			got := get(t, path)
			parses(t, c, []byte(got))
			if got != tc.want {
				t.Fatalf("connect wrote %q, want %q", got, tc.want)
			}
			if p := connect(t, c, m, s, false); len(p.Changes) != 0 {
				t.Fatalf("repeat connect changed files: %s", p.Diff())
			}
			disconnect(t, c, m)
			sameTree(t, tree(t, m), before)
		})
	}
}
