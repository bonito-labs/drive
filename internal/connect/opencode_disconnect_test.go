package connect

import (
	"os"
	"testing"
)

func TestOpenCodeDisconnectOnlyRecordedFile(t *testing.T) {
	for _, tc := range []struct {
		name    string
		index   int
		program string
	}{
		{"jsonc-same-program", 0, "Paper.exe"},
		{"jsonc-different-program", 0, "Sketch.exe"},
		{"json-same-program", 1, "Paper.exe"},
		{"json-different-program", 1, "Sketch.exe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, m := client(t, "opencode"), machine(t)
			m.OS = "windows"
			files := c.files(m)
			recorded, other := files[tc.index], files[1-tc.index]
			const original = `{"mcp":{"servers":{}}}`
			put(t, recorded, original)
			s := Server{Name: "bonito", Command: "Paper.exe", Args: []string{"blue"}}
			connect(t, c, m, s, false)
			const blue = `{"mcp":{"servers":{"bonito":{"type":"local","command":["Paper.exe","blue"]}}}}`
			if got := get(t, recorded); got != blue {
				t.Fatalf("recorded file is %q, want %q", got, blue)
			}

			green := `{"mcp":{"servers":{"bonito":{"type":"local","command":["` + tc.program + `","green"]}}}}`
			put(t, other, green)
			// Reconnect also sees blue first when it is in opencode.jsonc.
			if tc.index == 0 {
				if p := connect(t, c, m, s, false); len(p.Changes) != 0 {
					t.Fatal("reconnecting blue made changes")
				}
			}
			disconnect(t, c, m)
			if got := get(t, recorded); got != original {
				t.Errorf("recorded file was not restored: %q", got)
			}
			if got := get(t, other); got != green {
				t.Errorf("unrelated profile changed: %q", got)
			}
		})
	}
}

func TestOpenCodeDisconnectRenamedFile(t *testing.T) {
	c, m := client(t, "opencode"), machine(t)
	files := c.files(m)
	const original = `{"theme":"dark"}`
	put(t, files[1], original)
	connect(t, c, m, Server{Name: "bonito", Command: "Paper.exe", Args: []string{"blue"}}, false)
	if err := os.Rename(files[1], files[0]); err != nil {
		t.Fatal(err)
	}
	disconnect(t, c, m)
	if got := get(t, files[0]); got != original {
		t.Fatalf("renamed file is %q, want %q", got, original)
	}
}
