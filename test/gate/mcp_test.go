//go:build unix

package gate

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// agent speaks MCP to a command over stdio, as a coding agent does. It is the
// part of Claude Code or Codex that is faked.
type agent struct {
	cmd   *exec.Cmd
	in    io.WriteCloser
	lines chan []byte
	next  int
}

func startAgent(cmd *exec.Cmd) (*agent, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	a := &agent{cmd: cmd, in: in, lines: make(chan []byte, 16)}
	go func() {
		defer close(a.lines)
		scan := bufio.NewScanner(out)
		scan.Buffer(nil, 8<<20)
		for scan.Scan() {
			a.lines <- []byte(scan.Text())
		}
	}()
	if _, err := a.call("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "claude-code", "version": "0"}}); err != nil {
		a.close()
		return nil, err
	}
	return a, a.send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
}

func (a *agent) send(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = a.in.Write(append(data, '\n'))
	return err
}

func (a *agent) call(method string, params any) (json.RawMessage, error) {
	a.next++
	if err := a.send(map[string]any{"jsonrpc": "2.0", "id": a.next, "method": method, "params": params}); err != nil {
		return nil, err
	}
	timeout := time.After(30 * time.Second)
	for {
		select {
		case line, ok := <-a.lines:
			if !ok {
				return nil, errors.New("the MCP server ended")
			}
			var reply struct {
				ID            int
				Result, Error json.RawMessage
			}
			if json.Unmarshal(line, &reply) != nil || reply.ID != a.next {
				continue
			}
			if reply.Error != nil {
				return nil, fmt.Errorf("%s: %s", method, reply.Error)
			}
			return reply.Result, nil
		case <-timeout:
			return nil, fmt.Errorf("%s: no answer within 30 s", method)
		}
	}
}

// tool calls a tool and returns its text. A tool that reports an error is one.
func (a *agent) tool(name string, args map[string]any) (string, error) {
	raw, err := a.call("tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return "", err
	}
	var result struct {
		Content []struct{ Text string }
		IsError bool
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", err
	}
	var text strings.Builder
	for _, c := range result.Content {
		text.WriteString(c.Text)
	}
	if result.IsError {
		return "", fmt.Errorf("tool %s: %s", name, text.String())
	}
	return text.String(), nil
}

func (a *agent) close() {
	a.in.Close()
	done := make(chan struct{})
	go func() {
		for range a.lines {
		}
		a.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		a.cmd.Process.Kill()
		<-done
	}
}

// entry is what bonito connect wrote for Claude Code.
type entry struct {
	Command string
	Args    []string
	Env     map[string]string
}

func claudeEntry(config []byte) (entry, error) {
	var file struct{ McpServers map[string]entry }
	if err := json.Unmarshal(config, &file); err != nil {
		return entry{}, fmt.Errorf(".claude.json: %w", err)
	}
	e, ok := file.McpServers["bonito"]
	if !ok || e.Command == "" {
		return e, errors.New(".claude.json has no bonito entry")
	}
	return e, nil
}
