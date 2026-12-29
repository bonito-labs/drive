//go:build unix

package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/test/harness"
)

const version = "9.9.9"

// machine is where the quick start is typed: a throwaway home on this computer
// or a container.
type machine struct {
	home   string
	sh     func(line string) (string, error) // types one command
	read   func(file string) ([]byte, error)
	mounts func() ([]string, error)
	mcp    func(e entry) *exec.Cmd
	claude func(e entry, prompt string) (string, error) // asks a real Claude Code; nil to leave it out
}

// quickstart types the shortest true path to a mounted drive with Claude Code
// connected, then writes through the folder and reads through the agent's entry.
func (g *gate) quickstart(m machine, where, dist string) {
	url := "file://" + strings.ReplaceAll(dist, " ", "%20")
	var typed []string
	var installed string
	began := time.Now()
	type_ := func(line string) bool {
		typed = append(typed, line)
		out, err := m.sh(line)
		g.Logf("%s $ %s\n%s", where, line, out)
		installed += out
		if err != nil {
			g.broken("%s: command %d failed: %s: %.300s", where, len(typed), line, strings.TrimSpace(out))
		}
		return err == nil
	}
	if !type_(fmt.Sprintf("curl -fsSL '%s/install.sh' | BONITO_DOWNLOAD_URL='%s' sh", url, url)) ||
		!type_(`"$HOME/.local/bin/bonito" up`) {
		return
	}
	points, err := m.mounts()
	g.must(err)
	upMounted := len(points) > 0
	if !upMounted {
		if !type_(`"$HOME/.local/bin/bonito" mount`) {
			return
		}
		points, err = m.mounts()
		g.must(err)
	}
	if len(points) != 1 {
		g.broken("%s: no mounted drive after %d commands: %v", where, len(typed), points)
		return
	}
	if !type_(`"$HOME/.local/bin/bonito" connect claude --yes`) {
		return
	}
	said := fmt.Sprintf("written through the folder %d", time.Now().UnixNano())
	// Quoted for the shell of the machine.
	if out, err := m.sh(fmt.Sprintf("printf '%%s' '%s' > '%s/quickstart.txt'", said, points[0])); err != nil {
		g.broken("%s: writing in the mounted folder failed: %s", where, out)
		return
	}
	config, err := m.read(m.home + "/.claude.json")
	if err != nil {
		g.broken("%s: connect wrote no .claude.json: %v", where, err)
		return
	}
	e, err := claudeEntry(config)
	if err != nil {
		g.broken("%s: %v", where, err)
		return
	}
	a, err := startAgent(m.mcp(e))
	if err != nil {
		g.broken("%s: the configured MCP server does not start: %v", where, err)
		return
	}
	defer a.close()
	err = eventually(g.ctx, 60*time.Second, func() error {
		text, err := a.tool("read", map[string]any{"path": "quickstart.txt"})
		if err != nil {
			return err
		}
		if !strings.Contains(text, said) {
			return fmt.Errorf("read returned %.200q", text)
		}
		return nil
	})
	if err != nil {
		g.broken("%s: the agent cannot read what was written in the folder: %v", where, err)
		return
	}
	if m.claude != nil {
		answer, err := m.claude(e, "Read quickstart.txt on the Bonito drive and answer with its exact text only.")
		if err != nil || !strings.Contains(answer, said) {
			g.broken("%s: a real Claude Code did not read the file: %v %.300q", where, err, answer)
			return
		}
	}
	took := time.Since(began)
	g.note("%s: %d commands, %.1f s to the agent reading the file (limit 3 and 120 s)", where, len(typed), took.Seconds())
	if !upMounted {
		g.note("%s: bonito up does not mount", where)
	}
	if strings.Contains(installed, "not on your PATH") {
		g.note("%s: installer asks for a PATH line, counted as typing the full path instead", where)
	}
	if len(typed) > 3 {
		g.broken("%s: %d commands, over 3", where, len(typed))
	}
	if took > 2*time.Minute {
		g.broken("%s: %.0f s, over 120", where, took.Seconds())
	}
}

// dist is a release folder built from this tree, with the installer in it.
func (g *gate) dist() string {
	root, err := harness.ModuleRoot(g.ctx)
	g.must(err)
	dir := filepath.Join(g.TempDir(), "dist")
	release := exec.CommandContext(g.ctx, "bash", filepath.Join(root, "scripts", "release.sh"), version, dir)
	release.Env = append(os.Environ(), "SOURCE_DATE_EPOCH=1700000000")
	if out, err := release.CombinedOutput(); err != nil {
		g.Fatalf("release.sh: %v\n%s", err, out)
	}
	installer, err := os.ReadFile(filepath.Join(root, "packaging", "install.sh"))
	g.must(err)
	g.must(os.WriteFile(filepath.Join(dir, "install.sh"), installer, 0o644))
	return dir
}

func TestEasy(t *testing.T) {
	g := start(t)
	dist := g.dist()

	h := g.home()
	// No BONITO_HOME of our own choosing: the folder a Mac or Linux would use.
	h.Bonito = filepath.Join(h.Dir, "Library", "Application Support", "bonito")
	h.Setenv(harness.EnvHome, h.Bonito)
	// A kept address makes bonito up take a free port, with the command as typed.
	g.must(os.MkdirAll(filepath.Join(h.Bonito, "server"), 0o700))
	g.must(os.WriteFile(filepath.Join(h.Bonito, "server", "listen"), []byte("127.0.0.1:0\n"), 0o600))
	h.Setenv("PATH", "/usr/bin:/bin:/usr/sbin:/sbin")
	g.quickstart(machine{
		home: h.Dir,
		sh: func(line string) (string, error) {
			ctx, cancel := context.WithTimeout(g.ctx, 3*time.Minute)
			defer cancel()
			stdout, stderr, exit, err := h.Exec(ctx, "/bin/sh", "-c", line)
			if err == nil && exit != 0 {
				err = fmt.Errorf("exit %d", exit)
			}
			return stdout + stderr, err
		},
		read:   os.ReadFile,
		mounts: h.Mounts,
		mcp: func(e entry) *exec.Cmd {
			cmd := exec.CommandContext(g.ctx, e.Command, e.Args...)
			cmd.Env = []string{"HOME=" + h.Dir, "PATH=/usr/bin:/bin"}
			for k, v := range e.Env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			return cmd
		},
		claude: g.claude(h.Dir),
	}, "mac", dist)

	g.container(dist)
	if os.Getenv("BONITO_GATE_AGENTS") == "1" {
		g.note("on the mac a real Claude Code reads the file, in the container a faked one; the download is a local file")
	} else {
		g.note("Claude Code is faked: its config is read and its MCP command spoken to by the test; the download is a local file")
	}
}

// claude starts the Claude Code of whoever runs the gate, on their account, with
// nothing but the server that connect wrote down. It costs money, so it is
// left out unless BONITO_GATE_AGENTS says otherwise.
func (g *gate) claude(home string) func(entry, string) (string, error) {
	if os.Getenv("BONITO_GATE_AGENTS") != "1" {
		return nil
	}
	return func(e entry, prompt string) (string, error) {
		// Claude Code needs the real home for its sign-in. The server must never see that one.
		env := map[string]string{"HOME": home, "BONITO_HOME": filepath.Join(home, "Library", "Application Support", "bonito")}
		maps.Copy(env, e.Env)
		config, err := json.Marshal(map[string]any{"mcpServers": map[string]any{
			"bonito": map[string]any{"type": "stdio", "command": e.Command, "args": e.Args, "env": env}}})
		g.must(err)
		file := filepath.Join(g.TempDir(), "mcp.json")
		g.must(os.WriteFile(file, config, 0o600))
		ctx, cancel := context.WithTimeout(g.ctx, 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "claude", "-p", "--model", "claude-sonnet-5-6", "--strict-mcp-config", "--mcp-config", file,
			"--setting-sources", "", "--no-session-persistence", "--output-format", "json", "--tools", "", "--permission-mode", "dontAsk",
			"--allowedTools", "mcp__bonito", "--", prompt)
		cmd.Dir = g.TempDir()
		for _, name := range []string{"HOME", "USER", "LOGNAME", "SHELL", "LANG", "PATH", "TMPDIR", "__CF_USER_TEXT_ENCODING"} {
			cmd.Env = append(cmd.Env, name+"="+os.Getenv(name))
		}
		cmd.Env = append(cmd.Env, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
		out, err := cmd.Output()
		var said struct {
			Result string  `json:"result"`
			Cost   float64 `json:"total_cost_usd"`
		}
		if bad := json.Unmarshal(out, &said); bad != nil {
			return "", errors.Join(err, bad)
		}
		g.note("Claude Code cost %.2f dollars", said.Cost)
		return said.Result, err
	}
}

const containerName = "bonito-quality-gate"

// container runs the same path on a bare Linux with curl.
func (g *gate) container(dist string) {
	docker := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(g.ctx, 3*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		return string(out), err
	}
	if _, err := docker("info"); err != nil {
		g.open("Linux container not run: docker does not work here")
		return
	}
	// Refuses to start beside one that is already there.
	out, err := docker("run", "-d", "--name", containerName, "--device", "/dev/fuse", "--cap-add", "SYS_ADMIN",
		"--security-opt", "apparmor=unconfined", "alpine:latest", "sleep", "900")
	if err != nil {
		g.open("Linux container not run: %.200s", strings.TrimSpace(out))
		return
	}
	g.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if out, err := exec.CommandContext(ctx, "docker", "rm", "-f", containerName).CombinedOutput(); err != nil {
			g.Errorf("docker rm: %v: %s", err, out)
		}
	})
	if out, err := docker("exec", containerName, "apk", "add", "-q", "curl"); err != nil {
		g.open("Linux container not run: cannot add curl: %.200s", out)
		return
	}
	if out, err := docker("cp", dist, containerName+":/dist"); err != nil {
		g.open("Linux container not run: docker cp: %.200s", out)
		return
	}
	g.quickstart(machine{
		home: "/root",
		sh:   func(line string) (string, error) { return docker("exec", containerName, "sh", "-c", line) },
		read: func(file string) ([]byte, error) {
			out, err := docker("exec", containerName, "cat", file)
			if err != nil {
				return nil, errors.New(out)
			}
			return []byte(out), nil
		},
		mounts: func() ([]string, error) {
			out, err := docker("exec", containerName, "sh", "-c", `awk '$2 ~ "^/root/" {print $2}' /proc/mounts`)
			return strings.Fields(out), err
		},
		mcp: func(e entry) *exec.Cmd {
			args := []string{"exec", "-i"}
			for k, v := range e.Env {
				args = append(args, "-e", k+"="+v)
			}
			return exec.CommandContext(g.ctx, "docker", append(append(args, containerName, e.Command), e.Args...)...)
		},
	}, "Linux container", "/dist")
}
