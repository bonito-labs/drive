package connect

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files")

const token = "bon_SECRET0123456789"

var (
	stdio  = Server{Name: "bonito", Command: "/usr/local/bin/bonito", Args: []string{"mcp", "--agent", "x"}, Token: token}
	remote = Server{Name: "bonito", URL: "https://drive.example/mcp", Token: token}
)

func machine(t *testing.T, env ...string) Machine {
	t.Helper()
	vars := map[string]string{}
	for i := 0; i+1 < len(env); i += 2 {
		vars[env[i]] = env[i+1]
	}
	return Machine{Home: t.TempDir(), OS: "linux", Getenv: func(k string) string { return vars[k] }}
}

func client(t *testing.T, id string) Client {
	t.Helper()
	c, err := Find(id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func put(t *testing.T, path string, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// tree is every file and folder under the home, with file contents.
func tree(t *testing.T, m Machine) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(m.Home, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == m.Home {
			return err
		}
		rel, _ := filepath.Rel(m.Home, path)
		switch {
		case d.IsDir():
			out[rel+"/"] = ""
		case d.Type()&fs.ModeSymlink != 0:
			out[rel], err = os.Readlink(path)
		default:
			out[rel] = get(t, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameTree(t *testing.T, got, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if g, ok := got[k]; !ok {
			t.Errorf("%s is gone", k)
		} else if g != v {
			t.Errorf("%s is %q, want %q", k, g, v)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s was left behind: %q", k, got[k])
		}
	}
}

func apply(t *testing.T, p *Plan, err error) *Plan {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if d := p.Diff(); strings.Contains(d, "SECRET") {
		t.Fatalf("the diff shows the token:\n%s", d)
	}
	if err := p.Apply(); err != nil {
		t.Fatal(err)
	}
	return p
}

func connect(t *testing.T, c Client, m Machine, s Server, skill bool) *Plan {
	t.Helper()
	p, err := c.Connect(m, s, skill)
	return apply(t, p, err)
}

func disconnect(t *testing.T, c Client, m Machine) *Plan {
	t.Helper()
	p, err := c.Disconnect(m, "bonito")
	return apply(t, p, err)
}

// parses checks a written file with a reader that is not ours.
func parses(t *testing.T, c Client, data []byte) {
	t.Helper()
	if c.format == formatTOML {
		if _, err := parseTOML(data); err != nil {
			t.Fatalf("%v\n%q", err, data)
		}
		return
	}
	if !json.Valid(strict(data)) {
		t.Fatalf("not JSON: %q", data)
	}
}

// strict turns JSONC into JSON for encoding/json.
func strict(data []byte) []byte {
	data = bytes.TrimPrefix(data, []byte("\ufeff"))
	var out []byte
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case c == '"':
			j := i + 1
			for ; data[j] != '"'; j++ {
				if data[j] == '\\' {
					j++
				}
			}
			out = append(out, data[i:j+1]...)
			i = j
		case c == '/' && i+1 < len(data) && data[i+1] == '/':
			for i+1 < len(data) && data[i+1] != '\n' && data[i+1] != '\r' {
				i++
			}
		case c == '/' && i+1 < len(data) && data[i+1] == '*':
			i += 3 + bytes.Index(data[i+2:], []byte("*/"))
		case c == '}' || c == ']':
			t := bytes.TrimRight(out, " \t\r\n")
			if len(t) > 0 && t[len(t)-1] == ',' {
				out = t[:len(t)-1]
			}
			out = append(out, c)
		default:
			out = append(out, c)
		}
	}
	return out
}

func golden(t *testing.T) map[string][2]string {
	t.Helper()
	files, err := filepath.Glob("testdata/*.in")
	if err != nil || len(files) == 0 {
		t.Fatal("no golden files", err)
	}
	out := map[string][2]string{}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".in")
		id, _, _ := strings.Cut(name, "__")
		out[name] = [2]string{id, get(t, f)}
	}
	return out
}

func server(c Client) Server {
	switch c.ID {
	case "claude", "codex", "cursor", "vscode", "gemini", "opencode":
		return remote
	}
	s := stdio
	if c.ID == "windsurf" || c.ID == "zed" {
		s = remote
	}
	return s
}

func TestGolden(t *testing.T) {
	for name, g := range golden(t) {
		t.Run(name, func(t *testing.T) {
			c, m := client(t, g[0]), machine(t)
			path := c.files(m)[0]
			if c.ID == "opencode" {
				path = c.files(m)[1]
			}
			put(t, path, g[1])
			before := tree(t, m)

			connect(t, c, m, server(c), true)
			got := get(t, path)
			parses(t, c, []byte(got))
			want := "testdata/" + name + ".want"
			if *update {
				put(t, want, got)
			}
			if w := get(t, want); got != w {
				t.Errorf("connect wrote\n%q\nwant\n%q", got, w)
			}
			if p := connect(t, c, m, server(c), true); len(p.Changes) != 0 {
				t.Errorf("connecting twice changes %s:\n%s", p.Changes[0].Path, p.Diff())
			}
			disconnect(t, c, m)
			sameTree(t, tree(t, m), before)
			if p := disconnect(t, c, m); len(p.Changes) != 0 {
				t.Errorf("disconnecting twice changes something:\n%s", p.Diff())
			}

			// Without the receipt the other settings still come back as they were.
			connect(t, c, m, server(c), false)
			if err := os.RemoveAll(bonitoHome(m)); err != nil {
				t.Fatal(err)
			}
			disconnect(t, c, m)
			old, err := c.parse([]byte(g[1]))
			if err != nil {
				t.Fatal(err)
			}
			now, err := c.parse([]byte(get(t, path)))
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := now.entry("bonito"); ok {
				t.Error("the entry is still there")
			}
			if a, b := jsonText(old.others("bonito")), jsonText(now.others("bonito")); a != b {
				t.Errorf("settings changed: %s, was %s", b, a)
			}
		})
	}
}

func TestNewFiles(t *testing.T) {
	for _, c := range Clients() {
		t.Run(c.ID, func(t *testing.T) {
			for _, os := range []string{"linux", "darwin", "windows"} {
				m := machine(t)
				m.OS = os
				if c.Installed(m) {
					t.Fatal("installed in an empty home")
				}
				p := connect(t, c, m, server(c), true)
				for _, ch := range p.Changes {
					checkMode(t, ch.Path, 0o600)
					if dir := filepath.Dir(ch.Path); dir != m.Home {
						checkMode(t, dir, 0o700)
					}
				}
				parses(t, c, []byte(get(t, c.files(m)[0])))
				if c.ID != "claude" && !c.Installed(m) {
					t.Error("not installed after connect")
				}
				if (c.skills != nil) != (len(p.Changes) == 4) {
					t.Errorf("%d changes", len(p.Changes))
				}
				disconnect(t, c, m)
				sameTree(t, tree(t, m), map[string]string{})
			}
		})
	}
}

func checkMode(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != want {
		t.Errorf("%s has mode %o, want %o", path, fi.Mode().Perm(), want)
	}
}

func TestPaths(t *testing.T) {
	env := []string{
		"CLAUDE_CONFIG_DIR", "/e/claude", "CODEX_HOME", "/e/codex", "COPILOT_HOME", "/e/copilot",
		"GEMINI_CLI_HOME", "/e/gem", "XDG_CONFIG_HOME", "/e/xdg", "APPDATA", "/e/appdata",
	}
	m := machine(t, env...)
	for _, tc := range []struct{ id, os, want string }{
		{"claude", "linux", "/e/claude/.claude.json"},
		{"claude-desktop", "linux", "/e/xdg/Claude/claude_desktop_config.json"},
		{"claude-desktop", "windows", "/e/appdata/Claude/claude_desktop_config.json"},
		{"claude-desktop", "darwin", "~/Library/Application Support/Claude/claude_desktop_config.json"},
		{"codex", "linux", "/e/codex/config.toml"},
		{"cursor", "linux", "~/.cursor/mcp.json"},
		{"vscode", "linux", "/e/copilot/mcp-config.json"},
		{"gemini", "linux", "/e/gem/.gemini/settings.json"},
		{"opencode", "darwin", "/e/xdg/opencode/opencode.jsonc"},
		{"windsurf", "linux", "~/.config/devin/mcp_config.json"},
		{"windsurf", "windows", "/e/appdata/devin/mcp_config.json"},
		{"zed", "linux", "/e/xdg/zed/settings.json"},
		{"zed", "darwin", "~/.config/zed/settings.json"},
		{"zed", "windows", "/e/appdata/Zed/settings.json"},
	} {
		m.OS = tc.os
		want := strings.Replace(tc.want, "~", m.Home, 1)
		if got := client(t, tc.id).files(m)[0]; got != filepath.FromSlash(want) {
			t.Errorf("%s on %s: %s, want %s", tc.id, tc.os, got, want)
		}
	}
	plain := machine(t)
	if got := client(t, "claude").files(plain)[0]; got != plain.home(".claude.json") {
		t.Error("claude without CLAUDE_CONFIG_DIR:", got)
	}
}

func TestFind(t *testing.T) {
	for alias, id := range map[string]string{"Claude-Code": "claude", "devin": "windsurf", "copilot": "vscode", "zed": "zed"} {
		if c := client(t, alias); c.ID != id {
			t.Errorf("%s found %s", alias, c.ID)
		}
	}
	_, err := Find("emacs")
	for _, c := range Clients() {
		if err == nil || !strings.Contains(err.Error(), c.ID) {
			t.Errorf("error does not list %s: %v", c.ID, err)
		}
	}
}

func TestEntries(t *testing.T) {
	refs := map[string]string{
		"claude": `"Bearer ${BONITO_TOKEN}"`, "codex": `bearer_token_env_var = "BONITO_TOKEN"`,
		"cursor": `"Bearer ${env:BONITO_TOKEN}"`, "vscode": `"Bearer ${BONITO_TOKEN}"`,
		"gemini": `"httpUrl": "https://drive.example/mcp"`, "opencode": `"Bearer {env:BONITO_TOKEN}"`,
		"windsurf": "", "zed": "", "claude-desktop": "",
	}
	for _, c := range Clients() {
		m := machine(t)
		s := remote
		s.Token = ""
		p, err := c.Connect(m, s, false)
		if ref := refs[c.ID]; ref == "" {
			if err == nil {
				t.Errorf("%s accepted an address without a token", c.ID)
			}
		} else {
			apply(t, p, err)
			if got := get(t, c.files(m)[0]); !strings.Contains(got, ref) {
				t.Errorf("%s wrote %s, want %s", c.ID, got, ref)
			}
			disconnect(t, c, m)
			sameTree(t, tree(t, m), map[string]string{})
		}

		m = machine(t)
		p = connect(t, c, m, stdio, false)
		for _, ch := range p.Changes {
			if bytes.Contains(ch.After, []byte("SECRET")) {
				t.Errorf("%s: the token was written for a command entry to %s", c.ID, ch.Path)
			}
		}
		if c.ID == "claude-desktop" {
			continue
		}
		m = machine(t)
		connect(t, c, m, remote, false)
		if got := get(t, c.files(m)[0]); !strings.Contains(got, "Bearer "+token) {
			if c.ID != "claude-desktop" {
				t.Errorf("%s did not write the header: %s", c.ID, got)
			}
		}
		receipt, _ := filepath.Glob(filepath.Join(bonitoHome(m), "connect", "*"))
		// The receipt and the origin of the file it is about.
		if len(receipt) != 2 || strings.Contains(get(t, receipt[0])+get(t, receipt[1]), "SECRET") {
			t.Errorf("%s: the receipt holds the token or is missing: %v", c.ID, receipt)
		}
		// A new token replaces the old one, and neither shows.
		s = remote
		s.Token = "bon_SECRETnew"
		p = connect(t, c, m, s, false)
		if d := p.Diff(); !strings.Contains(d, "- ") || !strings.Contains(d, "bon_…") {
			t.Errorf("%s: diff of a new token:\n%s", c.ID, d)
		}
		disconnect(t, c, m)
		sameTree(t, tree(t, m), map[string]string{})
	}
}

func TestRefuses(t *testing.T) {
	for name, tc := range map[string]struct{ id, in, want string }{
		"parse":         {"claude", "{\n \"a\": 1,\n \"b\" SECRETX\n}", "line 3"},
		"comment":       {"claude", "{\n // SECRETX\n}", "line 2"},
		"comma":         {"claude-desktop", "{\"a\":1,}", "line 1"},
		"unclosed":      {"zed", "{\n\"a\": \"SECRETX", "line 2"},
		"after":         {"cursor", "{}\n{}", "line 2"},
		"duplicate":     {"cursor", "{\"SECRETX\":1,\n\"SECRETX\":2}", "line 2: a key appears twice"},
		"not an object": {"cursor", "[1]", "must hold an object"},
		"servers list":  {"cursor", "{\"mcpServers\": []}", "must hold an object"},
		"toml":          {"codex", "a = 1\nb = SECRETX\n", "line 2"},
		"toml twice":    {"codex", "[a]\nk=1\n[a]\n", "line 3"},
		"toml key":      {"codex", "k=1\nk=2\n", "line 2"},
		"toml inline":   {"codex", "mcp_servers = { a = { command = \"SECRETX\" } }\n", "mcp_servers"},
		"toml array":    {"codex", "[[mcp_servers]]\n", "line 1"},
		"foreign":       {"cursor", `{"mcpServers": {"bonito": {"command": "SECRETX"}}}`, "bonito-drive"},
		"foreign url":   {"claude", `{"mcpServers": {"bonito": {"type": "http", "url": "https://SECRETX.example"}}}`, "did not set up"},
		"foreign value": {"claude", `{"mcpServers": {"bonito": 1}}`, "did not set up"},
		"foreign table": {"codex", "[mcp_servers.bonito]\ncommand = \"SECRETX\"\n", "did not set up"},
		"foreign sub":   {"codex", "[mcp_servers.bonito.env]\nA = \"SECRETX\"\n", "did not set up"},
		"foreign dot":   {"codex", "mcp_servers.bonito.command = \"SECRETX\"\n", "did not set up"},
		"foreign quote": {"codex", "[mcp_servers.\"bonito\"]\ncommand = 'SECRETX'\n", "did not set up"},
		"foreign line":  {"codex", "[mcp_servers]\nbonito = { command = \"SECRETX\" }\n", "did not set up"},
	} {
		t.Run(name, func(t *testing.T) {
			c, m := client(t, tc.id), machine(t)
			path := c.files(m)[0]
			put(t, path, tc.in)
			_, cerr := c.Connect(m, server(c), true)
			_, derr := c.Disconnect(m, "bonito")
			for _, err := range []error{cerr, derr} {
				if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("error %v, want the path and %q", err, tc.want)
				}
				if err != nil && strings.Contains(strings.ReplaceAll(err.Error(), path, ""), "SECRET") {
					t.Errorf("error quotes the file: %v", err)
				}
			}
		})
	}
}

func TestBadServer(t *testing.T) {
	c, m := client(t, "claude"), machine(t)
	for _, s := range []Server{
		{Name: "bonito"},
		{Name: "Bad Name", Command: "bonito"},
		{Name: "servers", Command: "bonito"},
		{Name: "bonito", URL: "ftp://" + token, Token: token},
		{Name: "bonito", URL: remote.URL, Token: "bon_SECRET\"\n"},
		{Name: "bonito", Command: "bonito", Args: []string{"--token", token}, Token: token},
		{Name: "bonito", Command: "bonito", Env: map[string]string{"X": token}, Token: token},
		{Name: "bonito", Command: "bonito", Env: map[string]string{"BONITO_TOKEN": "x"}},
	} {
		if _, err := c.Connect(m, s, true); err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%+v: %v", s, err)
		}
	}
}

// The person, or the client, rewrites the file after we connected.
func TestEditedSince(t *testing.T) {
	c, m := client(t, "claude"), machine(t)
	path := c.files(m)[0]
	put(t, path, "{\n  \"a\": 1\n}\n")
	connect(t, c, m, remote, false)
	put(t, path, strings.Replace(get(t, path), `"a": 1`, `"a": 2`, 1))
	disconnect(t, c, m)
	if got := get(t, path); got != "{\n  \"a\": 2\n}\n" {
		t.Errorf("got %q", got)
	}

	// A parent the person had is kept, even empty.
	put(t, path, `{"mcpServers": {}, "a": 1}`)
	connect(t, c, m, remote, false)
	put(t, path, strings.Replace(get(t, path), `"a": 1`, `"a": 2`, 1))
	disconnect(t, c, m)
	if got := get(t, path); got != `{"mcpServers": {}, "a": 2}` {
		t.Errorf("got %q", got)
	}

	// With no receipt there is no telling, so an empty parent goes.
	put(t, path, `{"a": 1, "mcpServers": {"bonito": {"command": "bonito", "args": ["mcp", "--agent", "claude"]}}}`)
	disconnect(t, c, m)
	if got := get(t, path); got != `{"a": 1}` {
		t.Errorf("got %q", got)
	}
}

func TestReconnectKeepsAdditions(t *testing.T) {
	for _, tc := range []struct{ id, find, add, want string }{
		{"claude", `"type": "http",`, ` "timeout": 5,`, `"timeout": 5`},
		{"vscode", `["*"]`, "", `"tools": ["read"]`},
		{"codex", "[mcp_servers.bonito]\n", "startup_timeout_sec = 20 # slow\n", "startup_timeout_sec = 20\n"},
		{"codex", "[mcp_servers.bonito]\n", "tools.read.approval_mode = \"approve\"\n", "tools.read.approval_mode = \"approve\"\n"},
	} {
		c, m := client(t, tc.id), machine(t)
		path := c.files(m)[0]
		connect(t, c, m, remote, false)
		if tc.id == "vscode" {
			put(t, path, strings.Replace(get(t, path), tc.find, `["read"]`, 1))
		} else {
			put(t, path, strings.Replace(get(t, path), tc.find, tc.find+tc.add, 1))
		}
		if p := connect(t, c, m, remote, false); len(p.Changes) != 0 {
			t.Errorf("%s: an added setting caused a change:\n%s", tc.id, p.Diff())
		}
		s := remote
		s.URL = "https://other.example/mcp"
		connect(t, c, m, s, false)
		got := get(t, path)
		parses(t, c, []byte(got))
		if !strings.Contains(got, tc.want) || !strings.Contains(got, s.URL) || strings.Contains(got, remote.URL) {
			t.Errorf("%s: %s", tc.id, got)
		}
		disconnect(t, c, m)
		if got, _ := os.ReadFile(path); bytes.Contains(got, []byte("bonito")) {
			t.Errorf("%s: left %s", tc.id, got)
		}
	}
}

func TestReconnectChanged(t *testing.T) {
	for _, id := range []string{"claude", "codex"} {
		c, m := client(t, id), machine(t)
		path := c.files(m)[0]
		in := map[string]string{"claude": "{\n \"z\": 1\n}", "codex": "z = 1"}[id]
		put(t, path, in)
		connect(t, c, m, remote, false)
		connect(t, c, m, stdio, false)
		got := get(t, path)
		if strings.Contains(got, "drive.example") || !strings.Contains(got, stdio.Command) || strings.Count(got, "bonito") != 2 && id == "claude" {
			t.Errorf("%s: %s", id, got)
		}
		disconnect(t, c, m)
		if get(t, path) != in {
			t.Errorf("%s: %q, want %q", id, get(t, path), in)
		}
	}
}

// What a person wrote for bonito themselves is theirs.
func TestHandWrittenEntryIsLeftAlone(t *testing.T) {
	c, m := client(t, "cursor"), machine(t)
	path := c.files(m)[0]
	put(t, path, `{"mcpServers": {"bonito": {"command": "/opt/bin/bonito", "args": ["mcp", "--drive", "photos"], "env": {"K": "v"}}}}`)
	if _, err := c.Connect(m, stdio, false); err == nil || !strings.Contains(err.Error(), "did not set up") {
		t.Error(err)
	}
	if _, err := c.Disconnect(m, "bonito"); err == nil || !strings.Contains(err.Error(), "did not set up") {
		t.Error(err)
	}
}

func TestSecondConfigFolderNeedsAnotherName(t *testing.T) {
	c, m := client(t, "claude"), machine(t)
	before := tree(t, m)
	connect(t, c, m, stdio, true)
	other, folder := m, filepath.Join(m.Home, "work")
	other.Getenv = func(k string) string {
		if k == "CLAUDE_CONFIG_DIR" {
			return folder
		}
		return m.Getenv(k)
	}
	if _, err := c.Connect(other, stdio, true); err == nil || !strings.Contains(err.Error(), "another name") {
		t.Fatal(err)
	}
	disconnect(t, c, other) // finds it where it is
	sameTree(t, tree(t, m), before)
}

// Entries written by hand in the other TOML forms are replaced and removed whole.
func TestTOMLForms(t *testing.T) {
	c := client(t, "codex")
	for _, in := range []string{
		"a = 1\nmcp_servers.bonito.command = \"bonito\"\nmcp_servers.bonito.args = [\"mcp\", \"--agent\", \"x\"]\n[z]\nb = 2\n",
		"[mcp_servers]\nbonito = { command = \"bonito\", args = [\"mcp\", \"--agent\", \"x\"], env = { A = \"1\" } }\nx.command = \"x\"\n",
		"[mcp_servers]\n\"bonito\".command = 'bonito'\nbonito.args = [\n  \"mcp\", # the server\n  \"--agent\",\n]\n",
		"[mcp_servers.\"bonito\"]\ncommand = \"bonito\"\nargs = [\"mcp\", \"--agent\", \"x\"]\n\n[mcp_servers.bonito.env]\nA = \"1\"\n\n[z]\nb = 2\n",
		"[mcp_servers.bonito.env]\nA = \"1\"\n[z]\nb = 2\n[mcp_servers.bonito]\ncommand = \"bonito\"\nargs = [\"mcp\", \"--agent\", \"x\"]",
	} {
		m := machine(t)
		path := c.files(m)[0]
		put(t, path, in)
		s := stdio
		s.Env = map[string]string{"B": "2"}
		connect(t, c, m, s, false)
		got := get(t, path)
		parses(t, c, []byte(got))
		if strings.Contains(got, `A = "1"`) || !strings.Contains(got, `B = "2"`) {
			t.Errorf("from %q got %q", in, got)
		}
		doc, _ := c.parse([]byte(got))
		old, _ := c.parse([]byte(in))
		if a, b := jsonText(old.others("bonito")), jsonText(doc.others("bonito")); a != b {
			t.Errorf("from %q: %s, was %s", in, b, a)
		}
		put(t, path, in)
		disconnect(t, c, m)
		if got := get(t, path); strings.Contains(got, "bonito") {
			t.Errorf("from %q left %q", in, got)
		} else {
			parses(t, c, []byte(got))
		}
	}
}

func TestTwoNames(t *testing.T) {
	for _, order := range [][]string{{"bonito", "bonito-research"}, {"bonito-research", "bonito"}} {
		for _, id := range []string{"claude", "codex"} {
			c, m := client(t, id), machine(t)
			for _, name := range []string{"bonito", "bonito-research"} {
				s := remote
				s.Name = name
				connect(t, c, m, s, true)
			}
			for _, name := range order {
				p, err := c.Disconnect(m, name)
				apply(t, p, err)
			}
			sameTree(t, tree(t, m), map[string]string{})
		}
	}
}

func TestSharedSkill(t *testing.T) {
	codex, zed := client(t, "codex"), client(t, "zed")
	for _, order := range [][]Client{{codex, zed}, {zed, codex}} {
		m := machine(t)
		connect(t, codex, m, remote, true)
		connect(t, zed, m, remote, true)
		skill := m.home(".agents", "skills", "bonito", "SKILL.md")
		disconnect(t, order[0], m)
		get(t, skill)
		disconnect(t, order[1], m)
		sameTree(t, tree(t, m), map[string]string{})
	}
}

func TestSkill(t *testing.T) {
	c, m := client(t, "claude"), machine(t)
	path := m.home(".claude", "skills", "bonito", "SKILL.md")
	connect(t, c, m, remote, true)
	text := get(t, path)
	if n := strings.Count(text, "\n"); n >= 40 || !strings.HasPrefix(text, "---\nname: bonito\n") || strings.Contains(text, "{{") {
		t.Errorf("%d lines:\n%s", n, text)
	}
	for _, tool := range strings.Fields("list grep read write edit change move delete history restore undo bonito") {
		if !strings.Contains(text, tool) {
			t.Error("the skill does not name", tool)
		}
	}
	for _, part := range []string{`{"path":"orders/review.md","inputs":true}`, "file_id", "recorded reads", "unknown"} {
		if !strings.Contains(text, part) {
			t.Errorf("the installed skill lacks %q for checking a report's sources", part)
		}
	}

	// Where the command line cannot tell that an agent runs it, it acts as the
	// person, so no skill may send an agent there.
	for _, c := range Clients() {
		if c.skills == nil {
			continue
		}
		m := machine(t)
		connect(t, c, m, remote, true)
		text := strings.ReplaceAll(get(t, c.skillPath(m, "bonito")), "\n", " ")
		sends, warns := strings.Contains(text, "In your shell it has the access you were connected with"), strings.Contains(text, "act as your user") || strings.Contains(text, "acts as your user")
		if !warns || c.InShell() && !sends || !c.InShell() && sends && !strings.Contains(text, "if you are Claude Code, Codex, Cursor or Gemini CLI") {
			t.Errorf("%s:\n%s", c.ID, text)
		}
	}

	// An older skill of ours is brought up to date.
	old := "---\nname: bonito\n---\n{{.Marker}}\nold\n"
	line := "<!-- installed by bonito connect " + sum([]byte(strings.Replace(old, "{{.Marker}}", "", 1))) + " -->"
	put(t, path, strings.Replace(old, "{{.Marker}}", line, 1))
	connect(t, c, m, remote, true)
	if get(t, path) != text {
		t.Error("an older skill was not updated")
	}

	for _, mine := range []string{text + "my note\n", "my own skill\n"} {
		put(t, path, mine)
		p := connect(t, c, m, remote, true)
		if get(t, path) != mine || !strings.Contains(strings.Join(p.Notes, " "), path) {
			t.Error("an edited skill was not kept with a note", p.Notes)
		}
		p = disconnect(t, c, m)
		if get(t, path) != mine || !strings.Contains(strings.Join(p.Notes, " "), path) {
			t.Error("an edited skill was not kept with a note", p.Notes)
		}
		connect(t, c, m, remote, true)
	}
}

func TestSymlink(t *testing.T) {
	c, m := client(t, "cursor"), machine(t)
	real, link := m.home("dotfiles", "mcp.json"), c.files(m)[0]
	put(t, real, "{}\n")
	put(t, m.home(".cursor", "keep"), "")
	if err := os.Symlink(filepath.Join("..", "dotfiles", "mcp.json"), link); err != nil {
		t.Skip(err)
	}
	before := tree(t, m)
	connect(t, c, m, remote, false)
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Fatal("the link was replaced", err)
	}
	if !strings.Contains(get(t, real), "drive.example") {
		t.Error("the target was not written")
	}
	disconnect(t, c, m)
	sameTree(t, tree(t, m), before)

	// A link to a file that is not there yet keeps the link and its target file.
	if err := os.Remove(real); err != nil {
		t.Fatal(err)
	}
	connect(t, c, m, remote, false)
	get(t, real)
	disconnect(t, c, m)
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Error("the link was removed", err)
	}
}

func TestMode(t *testing.T) {
	c, m := client(t, "cursor"), machine(t)
	path := c.files(m)[0]
	put(t, path, "{}")
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	p := connect(t, c, m, remote, false)
	checkMode(t, path, 0o644)
	if runtime.GOOS != "windows" && !strings.Contains(strings.Join(p.Notes, " "), "chmod 600") {
		t.Error("no note about a readable token", p.Notes)
	}
}

func TestChangedSincePlan(t *testing.T) {
	c, m := client(t, "claude"), machine(t)
	path := c.files(m)[0]
	for _, start := range []string{"{}", ""} {
		if start != "" {
			put(t, path, start)
		} else if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		before := tree(t, m)
		p, err := c.Connect(m, remote, true)
		if err != nil {
			t.Fatal(err)
		}
		put(t, path, `{"numStartups": 2}`)
		err = p.Apply()
		if err == nil || !strings.Contains(err.Error(), "changed since") || strings.Contains(err.Error(), "SECRET") {
			t.Fatal(err)
		}
		before[".claude.json"] = `{"numStartups": 2}`
		sameTree(t, tree(t, m), before)
	}
}

// A file that changes after the first check, here because an earlier change
// writes through a link to it, stops the plan and is put back.
func TestChangedDuringApply(t *testing.T) {
	m := machine(t)
	a, b := m.home("a"), m.home("b")
	put(t, a, "old")
	if err := os.Symlink("a", b); err != nil {
		t.Skip(err)
	}
	before := tree(t, m)
	change := func(path, after string) Change {
		return Change{Path: path, Before: []byte("old"), After: []byte(after), Existed: true, Mode: 0o600}
	}
	p := Plan{Changes: []Change{change(a, "one"), change(b, "two")}}
	if err := p.Apply(); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatal(err)
	}
	sameTree(t, tree(t, m), before)
}

func TestReceiptHome(t *testing.T) {
	c, m := client(t, "cursor"), machine(t)
	own := filepath.Join(t.TempDir(), "own")
	m.Getenv = func(k string) string { return map[string]string{"BONITO_HOME": own}[k] }
	connect(t, c, m, remote, false)
	get(t, filepath.Join(own, "connect", "cursor.bonito.json"))
	disconnect(t, c, m)
	if _, err := os.Stat(own); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the folder made for receipts is still there", err)
	}
}

func TestRollback(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder that cannot be written")
	}
	c, m := client(t, "claude"), machine(t)
	put(t, c.files(m)[0], `{"a": 1}`)
	locked := m.home(".claude", "skills", "bonito")
	if err := os.MkdirAll(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o700) })
	before := tree(t, m)
	p, err := c.Connect(m, remote, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Changes) != 4 {
		t.Fatal("want the receipt, the config, its origin and the skill", len(p.Changes))
	}
	if err := p.Apply(); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatal(err)
	}
	sameTree(t, tree(t, m), before)
}

func TestReadOnly(t *testing.T) {
	c, m := client(t, "claude"), machine(t)
	path := c.files(m)[0]
	put(t, path, `{}`)
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o600) })
	before := tree(t, m)
	p, err := c.Connect(m, remote, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Apply(); err == nil || !strings.Contains(err.Error(), "read only") {
		t.Fatal(err)
	}
	sameTree(t, tree(t, m), before)
}

func TestHuge(t *testing.T) {
	c, m := client(t, "claude"), machine(t)
	var b strings.Builder
	b.WriteString("{\n  \"projects\": {")
	for i := range 20000 {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString("\n    \"/p/" + strings.Repeat("x", 1+i%7) + jsonText(i) + "\": {\"history\": [\"PRIVATE\", 9007199254740993]}")
	}
	b.WriteString("\n  }\n}\n")
	path := c.files(m)[0]
	put(t, path, b.String())
	p := connect(t, c, m, remote, false)
	if d := p.Diff(); strings.Contains(d, "PRIVATE") || len(d) > 600 {
		t.Errorf("diff shows other parts:\n%.600s", d)
	}
	p = disconnect(t, c, m)
	if d := p.Diff(); strings.Contains(d, "PRIVATE") {
		t.Error("diff shows other parts")
	}
	if get(t, path) != b.String() {
		t.Error("not the same as before")
	}
	if !slices.ContainsFunc(p.Changes, func(c Change) bool { return c.Path == path }) {
		t.Error("no change to the config")
	}
}
