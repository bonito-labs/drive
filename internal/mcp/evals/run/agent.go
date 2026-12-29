package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// job is one agent process.
type job struct {
	agent, program, model, way string
	work, tmp, settings        string // its folder, its temp folder, and one for files it must not see as work
	url, token, prompt         string
	about                      string // what the skill says it is for
	keep                       string // path of the transcript without extension; empty to keep none
}

// toolUse is one call an agent made.
type toolUse struct {
	Name   string `json:"name"`
	Error  bool   `json:"error,omitempty"`
	Answer string `json:"answer,omitempty"` // the start of an answer that is an error
	Agent  int    `json:"agent,omitempty"`  // 1 for the second agent
}

// transcript is what the event stream of one agent told.
type transcript struct {
	calls                        []toolUse
	turns, input, cached, output int
	cost                         float64
	failure                      string
	served                       []string // models the answers came from; codex does not say
}

var interpreters = []string{"python", "python3", "perl", "ruby", "node"}

// command is the program line of an agent. It reads no settings of the person
// who runs it, keeps no session and is offered our MCP server only.
func command(j job) ([]string, error) {
	switch j.agent {
	case "claude":
		servers := map[string]any{}
		if j.way == "mcp" {
			// The variable keeps the token out of the file.
			servers["bonito"] = map[string]any{"type": "http", "url": j.url, "headers": map[string]any{"Authorization": "Bearer ${BONITO_AGENT_TOKEN}"}}
		}
		config := filepath.Join(j.settings, "mcp.json")
		if err := writeJSON(config, map[string]any{"mcpServers": servers}); err != nil {
			return nil, err
		}
		argv := []string{j.program, "-p", "--model", j.model, "--strict-mcp-config", "--mcp-config", config,
			"--setting-sources", "", "--no-session-persistence", "--output-format", "stream-json", "--verbose"}
		tools := "Read,Edit,Write,Glob,Grep,Bash"
		if j.way == "mcp" {
			return append(argv, "--tools", "", "--permission-mode", "dontAsk", "--allowedTools", "mcp__bonito", "--", j.prompt), nil
		}
		// "//" starts an absolute path in a permission rule.
		inside := "/" + j.work + "/**"
		allow := []string{"Read(" + inside + ")", "Edit(" + inside + ")", "Glob", "Grep", "Bash"}
		var deny []string
		for _, name := range interpreters {
			deny = append(deny, "Bash("+name+":*)")
		}
		settings := filepath.Join(j.settings, "settings.json")
		// The sandbox is what holds shell commands to the folder. Rules per command
		// refuse ordinary ones, such as mv -n or a loop over files, after which the
		// agent gives up, and a baseline that cannot move a file says nothing.
		if err := writeJSON(settings, map[string]any{
			"permissions": map[string]any{"allow": allow, "deny": deny},
			// A shell command reaches the server on this computer.
			"sandbox": map[string]any{"enabled": true, "autoAllowBashIfSandboxed": true, "allowUnsandboxedCommands": false,
				"network": map[string]any{"allowLocalBinding": j.way == "mount"}},
		}); err != nil {
			return nil, err
		}
		if j.way == "mount" {
			// The skill lies in the home of the run, which claude does not read.
			plugin := filepath.Join(j.settings, "home", ".claude")
			if err := writeJSON(filepath.Join(plugin, ".claude-plugin", "plugin.json"), map[string]any{"name": "connected"}); err != nil {
				return nil, err
			}
			argv, tools = append(argv, "--plugin-dir", plugin), tools+",Skill"
		}
		return append(argv, "--tools", tools, "--permission-mode", "dontAsk", "--settings", settings, "--", j.prompt), nil
	case "codex":
		sandbox := "workspace-write"
		if j.way == "mcp" {
			sandbox = "read-only"
		}
		argv := []string{j.program, "exec", "--ephemeral", "--ignore-user-config", "--ignore-rules", "--skip-git-repo-check",
			"--json", "--model", j.model, "--cd", j.work, "--sandbox", sandbox}
		set := []string{`approval_policy="never"`, `web_search="disabled"`, `project_doc_max_bytes=0`,
			`sandbox_workspace_write.exclude_slash_tmp=true`, `sandbox_workspace_write.exclude_tmpdir_env_var=true`}
		if j.way == "mcp" {
			set = append(set, fmt.Sprintf("mcp_servers.bonito.url=%q", j.url),
				`mcp_servers.bonito.bearer_token_env_var="BONITO_AGENT_TOKEN"`, `mcp_servers.bonito.default_tools_approval_mode="approve"`)
		}
		if j.way == "mount" {
			// Codex lists its skills to the model by name, description and path. It
			// finds them in the real home only, so the run says the same itself.
			set = append(set, "sandbox_workspace_write.network_access=true", fmt.Sprintf("developer_instructions=%q",
				"Skills are local instructions in a SKILL.md file. Available: bonito ("+j.about+"), file: "+
					filepath.Join(j.settings, "home", ".agents", "skills", "bonito", "SKILL.md")+". Read the file when the task matches."))
		}
		for _, s := range set {
			argv = append(argv, "-c", s)
		}
		for _, f := range []string{"apps", "plugins", "multi_agent", "image_generation", "browser_use", "computer_use", "hooks", "goals"} {
			argv = append(argv, "--disable", f)
		}
		return append(argv, "--", j.prompt), nil
	}
	return nil, fmt.Errorf("unknown agent %q", j.agent)
}

func writeJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = os.WriteFile(path, data, 0o600)
	}
	return err
}

// environment is what an agent process gets. It keeps the real HOME, where the
// sign-in is, and none of the variables of a session that started the runner.
func environment(j job) []string {
	var env []string
	for _, name := range []string{"HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "TERM", "__CF_USER_TEXT_ENCODING"} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	path := os.Getenv("PATH")
	switch j.way {
	case "mcp":
		env = append(env, "BONITO_AGENT_TOKEN="+j.token)
	case "mount":
		path = filepath.Join(j.settings, "bin") + string(os.PathListSeparator) + path
		env = append(env, "BONITO_HOME="+filepath.Join(j.settings, "home", "bonito"))
	}
	return append(env, "PATH="+path, "TMPDIR="+j.tmp, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
}

var tokenLike = regexp.MustCompile(`bonito_[A-Za-z0-9_-]{16,}`)

func redact(text string, secrets []string) string {
	for _, s := range secrets {
		if s != "" {
			text = strings.ReplaceAll(text, s, "[token]")
		}
	}
	return tokenLike.ReplaceAllString(text, "[token]")
}

// runAgent runs one agent to its end and reads what it tells on the way. done
// is called for each call that came back, before the next line is read.
func runAgent(ctx context.Context, j job, secrets []string, done func(toolUse, string)) *transcript {
	t := &transcript{}
	argv, err := command(j)
	if err != nil {
		t.failure = err.Error()
		return t
	}
	keep := io.Discard
	if j.keep != "" {
		f, err := os.OpenFile(j.keep+".jsonl", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			t.failure = err.Error()
			return t
		}
		defer f.Close()
		keep = f
		line, _ := json.Marshal(map[string]any{"type": "runner", "argv": argv, "prompt": j.prompt})
		fmt.Fprintln(keep, redact(string(line), secrets))
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = j.work, environment(j), 10*time.Second
	ownGroup(cmd)
	var complaints tail
	cmd.Stderr = &complaints
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		t.failure = err.Error()
		return t
	}
	// Whatever the agent left running goes with it.
	defer killGroup(cmd)
	p := parser{t: t, done: done, secrets: secrets, open: map[string]pending{}, seen: map[string]bool{}}
	in := bufio.NewReader(out)
	for {
		line, err := in.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			fmt.Fprintln(keep, redact(string(bytes.TrimSpace(line)), secrets))
			if j.agent == "claude" {
				p.claude(line)
			} else {
				p.codex(line)
			}
		}
		if err != nil {
			break
		}
	}
	err = cmd.Wait()
	said := redact(strings.TrimSpace(string(complaints)), secrets)
	if j.keep != "" && said != "" {
		os.WriteFile(j.keep+".stderr", []byte(said+"\n"), 0o600)
	}
	if err != nil && t.failure == "" && ctx.Err() == nil {
		t.failure = err.Error()
		if said != "" {
			t.failure += ": " + start200(said[max(0, len(said)-200):])
		}
	}
	return t
}

// tail keeps the end of what is written to it.
type tail []byte

func (t *tail) Write(b []byte) (int, error) {
	*t = append(*t, b...)
	if extra := len(*t) - 64<<10; extra > 0 {
		*t = (*t)[extra:]
	}
	return len(b), nil
}

func start200(s string) string {
	if len(s) <= 200 {
		return s
	}
	n := 200
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

type pending struct{ name, input string }

type parser struct {
	t       *transcript
	done    func(toolUse, string)
	secrets []string
	open    map[string]pending
	seen    map[string]bool // messages of claude, whose parts come one by one
}

func (p *parser) finish(name, input, answer string, failed bool) {
	u := toolUse{Name: name, Error: failed}
	if failed {
		u.Answer = start200(redact(answer, p.secrets))
	}
	p.t.calls = append(p.t.calls, u)
	p.done(u, input)
}

func (p *parser) claude(line []byte) {
	var e struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		Message struct {
			Model   string          `json:"model"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Turns   int     `json:"num_turns"`
		Cost    float64 `json:"total_cost_usd"`
		IsError bool    `json:"is_error"`
		Result  string  `json:"result"`
		Usage   struct {
			Input  int `json:"input_tokens"`
			Write  int `json:"cache_creation_input_tokens"`
			Read   int `json:"cache_read_input_tokens"`
			Output int `json:"output_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(line, &e) != nil {
		return
	}
	if e.Type == "result" {
		p.t.turns, p.t.cost = e.Turns, e.Cost
		p.t.input, p.t.cached, p.t.output = e.Usage.Input+e.Usage.Write, e.Usage.Read, e.Usage.Output
		if e.IsError || e.Subtype != "success" {
			p.t.failure = start200(redact(strings.TrimSpace(e.Subtype+" "+e.Result), p.secrets))
		}
		return
	}
	// Claude Code signs what it says itself, such as a limit, with "<synthetic>".
	if m := e.Message.Model; m != "" && m != "<synthetic>" && !slices.Contains(p.t.served, m) {
		p.t.served = append(p.t.served, m)
	}
	var parts []struct {
		Type    string          `json:"type"`
		ID      string          `json:"id"`
		Name    string          `json:"name"`
		Input   json.RawMessage `json:"input"`
		For     string          `json:"tool_use_id"`
		Content json.RawMessage `json:"content"`
		IsError bool            `json:"is_error"`
	}
	if json.Unmarshal(e.Message.Content, &parts) != nil {
		return
	}
	for _, part := range parts {
		switch part.Type {
		case "tool_use":
			p.open[part.ID] = pending{strings.TrimPrefix(part.Name, "mcp__bonito__"), string(part.Input)}
		case "tool_result":
			if call, ok := p.open[part.For]; ok {
				delete(p.open, part.For)
				p.finish(call.name, call.input, texts(part.Content), part.IsError)
			}
		}
	}
}

// texts is the words in the content of an answer: a string, or a list of parts.
func texts(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	json.Unmarshal(raw, &parts)
	var out []string
	for _, part := range parts {
		out = append(out, part.Text)
	}
	return strings.Join(out, "\n")
}

func (p *parser) codex(line []byte) {
	var e struct {
		Type    string `json:"type"`
		Message string `json:"message"`
		Error   struct {
			Message string `json:"message"`
		} `json:"error"`
		Usage struct {
			Input  int `json:"input_tokens"`
			Cached int `json:"cached_input_tokens"`
			Output int `json:"output_tokens"`
		} `json:"usage"`
		Item struct {
			Type    string          `json:"type"`
			Tool    string          `json:"tool"`
			Args    json.RawMessage `json:"arguments"`
			Command string          `json:"command"`
			Changes json.RawMessage `json:"changes"`
			Output  string          `json:"aggregated_output"`
			Exit    *int            `json:"exit_code"`
			Status  string          `json:"status"`
			Result  struct {
				Content json.RawMessage `json:"content"`
				IsError bool            `json:"is_error"`
			} `json:"result"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		} `json:"item"`
	}
	if json.Unmarshal(line, &e) != nil {
		return
	}
	switch e.Type {
	case "turn.completed":
		p.t.input += e.Usage.Input - e.Usage.Cached
		p.t.cached += e.Usage.Cached
		p.t.output += e.Usage.Output
		p.t.failure = ""
	case "turn.failed":
		p.t.failure = start200(redact(e.Error.Message, p.secrets))
	case "error":
		p.t.failure = start200(redact(e.Message, p.secrets))
	case "item.completed":
		i := e.Item
		failed := i.Status == "failed" || i.Status == "declined"
		switch i.Type {
		case "mcp_tool_call":
			answer := texts(i.Result.Content)
			if i.Error != nil {
				answer, failed = i.Error.Message, true
			}
			p.finish(i.Tool, string(i.Args), answer, failed || i.Result.IsError)
		case "command_execution":
			p.finish("shell", i.Command, i.Output, failed || i.Exit != nil && *i.Exit != 0)
		case "file_change":
			p.finish("apply_patch", string(i.Changes), "the patch was not applied", failed)
		case "web_search":
			p.finish("web_search", "", "", failed)
		}
	}
}
