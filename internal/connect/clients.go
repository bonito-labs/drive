package connect

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

type format int

const (
	formatJSON  format = iota // no comments or trailing commas
	formatJSONC               // comments and trailing commas allowed
	formatTOML
)

// Client is one agent application.
type Client struct {
	ID, Name string

	aliases []string
	format  format
	dir     func(Machine) string
	files   func(Machine) []string // the first is where a new file goes
	keys    func(data []byte) []string
	skills  func(Machine) string // the user's skills folder; nil without skills
	entry   func(Server) ([]field, []string, error)
	owned   []string // the settings of an entry that Connect sets
	notes   []string
}

// Clients returns the agents Bonito can connect.
func Clients() []Client { return slices.Clone(clients) }

// Find returns the client with this id or alias.
func Find(id string) (Client, error) {
	want := strings.ToLower(strings.TrimSpace(id))
	var ids []string
	for _, c := range clients {
		if c.ID == want || slices.Contains(c.aliases, want) {
			return c, nil
		}
		ids = append(ids, c.ID)
	}
	return Client{}, fmt.Errorf("unknown agent %q; use one of: %s", id, strings.Join(ids, ", "))
}

func in(dir func(Machine) string, names ...string) func(Machine) []string {
	return func(m Machine) []string {
		out := make([]string, len(names))
		for i, n := range names {
			out[i] = filepath.Join(dir(m), n)
		}
		return out
	}
}

func under(dir func(Machine) string, name string) func(Machine) string {
	return func(m Machine) string { return filepath.Join(dir(m), name) }
}

func at(keys ...string) func([]byte) []string {
	return func([]byte) []string { return keys }
}

func dot(name, env string) func(Machine) string {
	return func(m Machine) string { return m.env(env, m.home(name)) }
}

func xdg(m Machine) string { return m.env("XDG_CONFIG_HOME", m.home(".config")) }

func appData(m Machine) string { return m.env("APPDATA", m.home("AppData", "Roaming")) }

var (
	claudeDir = dot(".claude", "CLAUDE_CONFIG_DIR")
	codexDir  = dot(".codex", "CODEX_HOME")
	cursorDir = func(m Machine) string { return m.home(".cursor") }
	vscodeDir = dot(".copilot", "COPILOT_HOME")
	geminiDir = func(m Machine) string { return filepath.Join(m.env("GEMINI_CLI_HOME", m.Home), ".gemini") }
	sharedDir = func(m Machine) string { return m.home(".agents") }

	desktopDir = func(m Machine) string {
		switch m.OS {
		case "darwin":
			return m.home("Library", "Application Support", "Claude")
		case "windows":
			return filepath.Join(appData(m), "Claude")
		}
		return filepath.Join(xdg(m), "Claude")
	}
	opencodeDir = func(m Machine) string {
		return m.env("OPENCODE_CONFIG_DIR", filepath.Join(xdg(m), "opencode"))
	}
	devinDir = func(m Machine) string {
		if m.OS == "windows" {
			return filepath.Join(appData(m), "devin")
		}
		return m.home(".config", "devin")
	}
	zedDir = func(m Machine) string {
		switch m.OS {
		case "darwin":
			return m.home(".config", "zed")
		case "windows":
			return filepath.Join(appData(m), "Zed")
		}
		return filepath.Join(m.env("FLATPAK_XDG_CONFIG_HOME", xdg(m)), "zed")
	}
)

// shape is how one client spells an entry.
type shape struct {
	stdioType, httpType string // "type" values; empty leaves the key out
	urlKey              string // "url" unless set
	transport           string // "transport" value for a remote server
	envRef              string // how the client writes a reference to TokenVar; empty if it cannot
}

func (sh shape) entry(name string) func(Server) ([]field, []string, error) {
	return func(s Server) ([]field, []string, error) {
		var out []field
		var notes []string
		if s.Command != "" {
			if sh.stdioType != "" {
				out = append(out, field{"type", sh.stdioType})
			}
			out = append(out, field{"command", s.Command}, field{"args", append([]string{}, s.Args...)})
			if len(s.Env) > 0 {
				out = append(out, field{"env", s.Env})
			}
			return out, nil, nil
		}
		auth, notes, err := sh.auth(name, s.Token)
		if err != nil {
			return nil, nil, err
		}
		if sh.httpType != "" {
			out = append(out, field{"type", sh.httpType})
		}
		key := sh.urlKey
		if key == "" {
			key = "url"
		}
		out = append(out, field{key, s.URL})
		if sh.transport != "" {
			out = append(out, field{"transport", sh.transport})
		}
		return append(out, field{"headers", map[string]string{"Authorization": auth}}), notes, nil
	}
}

func (sh shape) auth(name, token string) (string, []string, error) {
	if token != "" {
		return "Bearer " + token, nil, nil
	}
	if sh.envRef == "" {
		return "", nil, fmt.Errorf("%s cannot read the token from the environment; connect with a token", name)
	}
	return "Bearer " + sh.envRef, []string{envNote(name)}, nil
}

func envNote(name string) string {
	return fmt.Sprintf("Set %s in the environment %s starts from.", TokenVar, name)
}

var jsonOwned = []string{"type", "command", "args", "env", "url", "httpUrl", "headers", "transport"}

var clients = []Client{
	{
		ID: "claude", Name: "Claude Code", aliases: []string{"claude-code", "claudecode"},
		format: formatJSON, dir: claudeDir, keys: at("mcpServers"), skills: under(claudeDir, "skills"),
		files: func(m Machine) []string {
			return []string{filepath.Join(m.env("CLAUDE_CONFIG_DIR", m.Home), ".claude.json")}
		},
		entry: shape{stdioType: "stdio", httpType: "http", envRef: "${" + TokenVar + "}"}.entry("Claude Code"),
		owned: jsonOwned,
		notes: []string{"Start a new Claude Code session to load the change."},
	},
	{
		ID: "claude-desktop", Name: "Claude Desktop", aliases: []string{"desktop", "claude_desktop"},
		format: formatJSON, dir: desktopDir, keys: at("mcpServers"),
		files: in(desktopDir, "claude_desktop_config.json"),
		entry: func(s Server) ([]field, []string, error) {
			if s.Command == "" {
				return nil, nil, errors.New("the Claude Desktop config file only takes a command; use the bonito command, or add the address as a connector in its settings")
			}
			return shape{}.entry("Claude Desktop")(s)
		},
		owned: jsonOwned,
		notes: []string{"Quit Claude Desktop and open it again."},
	},
	{
		ID: "codex", Name: "Codex CLI", aliases: []string{"codex-cli"},
		format: formatTOML, dir: codexDir, skills: under(sharedDir, "skills"),
		files: in(codexDir, "config.toml"),
		entry: codexEntry,
		owned: []string{"command", "args", "env", "url", "bearer_token_env_var", "http_headers", "env_http_headers"},
		notes: []string{"Start a new Codex session to load the change."},
	},
	{
		ID: "cursor", Name: "Cursor",
		format: formatJSONC, dir: cursorDir, keys: at("mcpServers"), skills: under(cursorDir, "skills"),
		files: in(cursorDir, "mcp.json"),
		entry: shape{stdioType: "stdio", envRef: "${env:" + TokenVar + "}"}.entry("Cursor"),
		owned: jsonOwned,
		notes: []string{"Restart Cursor, then turn the server on in its MCP settings if it is off."},
	},
	{
		ID: "vscode", Name: "VS Code (Copilot)", aliases: []string{"vs-code", "code", "copilot"},
		format: formatJSONC, dir: vscodeDir, keys: at("mcpServers"), skills: under(vscodeDir, "skills"),
		files: in(vscodeDir, "mcp-config.json"),
		entry: func(s Server) ([]field, []string, error) {
			out, notes, err := shape{stdioType: "stdio", httpType: "http", envRef: "${" + TokenVar + "}"}.entry("VS Code")(s)
			return append(out, field{"tools", []string{"*"}}), notes, err
		},
		owned: jsonOwned,
		notes: []string{"In VS Code, start a new chat with the Copilot harness."},
	},
	{
		ID: "gemini", Name: "Gemini CLI", aliases: []string{"gemini-cli"},
		format: formatJSONC, dir: geminiDir, keys: at("mcpServers"), skills: under(geminiDir, "skills"),
		files: in(geminiDir, "settings.json"),
		entry: shape{urlKey: "httpUrl", envRef: "${" + TokenVar + "}"}.entry("Gemini CLI"),
		owned: jsonOwned,
		notes: []string{"Start a new Gemini CLI session to load the change."},
	},
	{
		ID: "opencode", Name: "OpenCode", aliases: []string{"open-code"},
		format: formatJSONC, dir: opencodeDir, keys: opencodeKeys, skills: under(opencodeDir, "skills"),
		files: in(opencodeDir, "opencode.jsonc", "opencode.json"),
		entry: opencodeEntry,
		owned: []string{"type", "command", "environment", "url", "oauth", "headers"},
		notes: []string{"Restart OpenCode to load the change."},
	},
	{
		ID: "windsurf", Name: "Windsurf (Devin Desktop)", aliases: []string{"devin", "devin-desktop", "cascade"},
		format: formatJSONC, dir: devinDir, keys: at("mcpServers"), skills: under(devinDir, "skills"),
		files: in(devinDir, "mcp_config.json"),
		entry: shape{transport: "http"}.entry("Windsurf"),
		owned: jsonOwned,
		notes: []string{"Restart Devin Desktop (version 3000.3 or newer) to load the change."},
	},
	{
		ID: "zed", Name: "Zed",
		format: formatJSONC, dir: zedDir, keys: at("context_servers"), skills: under(sharedDir, "skills"),
		files: in(zedDir, "settings.json"),
		entry: shape{}.entry("Zed"),
		owned: jsonOwned,
		notes: []string{"Check in Zed's agent settings that the server is running."},
	},
}

func codexEntry(s Server) ([]field, []string, error) {
	if s.Command != "" {
		return shape{}.entry("Codex")(s)
	}
	out := []field{{"url", s.URL}}
	if s.Token == "" {
		return append(out, field{"bearer_token_env_var", TokenVar}), []string{envNote("Codex")}, nil
	}
	return append(out, field{"http_headers", inline{"Authorization": "Bearer " + s.Token}}), nil, nil
}

func opencodeEntry(s Server) ([]field, []string, error) {
	if s.Command != "" {
		out := []field{{"type", "local"}, {"command", append([]string{s.Command}, s.Args...)}}
		if len(s.Env) > 0 {
			out = append(out, field{"environment", s.Env})
		}
		return out, nil, nil
	}
	auth, notes, err := shape{envRef: "{env:" + TokenVar + "}"}.auth("OpenCode", s.Token)
	return []field{{"type", "remote"}, {"url", s.URL}, {"oauth", false},
		{"headers", map[string]string{"Authorization": auth}}}, notes, err
}

// opencodeKeys keeps the layout the file already uses: 1.x lists servers right
// under "mcp", 2.x under "mcp.servers".
func opencodeKeys(data []byte) []string {
	root, err := parseJSON(data, false)
	if err == nil && root.root != nil {
		if mcp := root.root.get("mcp"); mcp != nil {
			if group := mcp.val.get("servers"); group != nil {
				if !opencodeServer(group.val) {
					return []string{"mcp", "servers"}
				}
				return []string{"mcp"}
			}
			for _, m := range mcp.val.members {
				if opencodeServer(m.val) {
					return []string{"mcp"}
				}
			}
		}
	}
	return []string{"mcp", "servers"}
}

// opencodeServer tells an entry from the 2.x "servers" group, whose members are
// all objects, even one named "type" or "enabled". A 1.x entry may hold only
// "enabled".
func opencodeServer(v *jsonValue) bool {
	for _, key := range []string{"type", "enabled"} {
		if m := v.get(key); m != nil && m.val.kind != '{' {
			return true
		}
	}
	return false
}
