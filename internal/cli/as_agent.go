package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

// agentsHere names the agents, as bonito connect does, whose shell this runs in.
// Of one that runs inside another, both leave their variables; Codex is asked
// about first since Claude Code starts it more often than the other way round.
func agentsHere(env Env) (agents []string) {
	for _, sign := range [][2]string{
		{"CODEX_SESSION_ID", "codex"}, {"CODEX_THREAD_ID", "codex"}, {"GEMINI_CLI", "gemini"}, {"CURSOR_AGENT", "cursor"},
		{"OPENCODE", "opencode"}, {"COPILOT_CLI", "vscode"}, {"CLAUDECODE", "claude"}, {"CLAUDE_CODE_SESSION_ID", "claude"},
	} {
		if env.Getenv(sign[0]) != "" && !slices.Contains(agents, sign[1]) {
			agents = append(agents, sign[1])
		}
	}
	return agents
}

// connectedAgent is the agent that runs this command, if a person connected it,
// with its access. Then its shell may do no more than its tools. This is no
// wall, as the agent can read the files of the person: it keeps an agent that
// means well inside its limits, and its name in the history.
func connectedAgent(env Env) (agent string, a agentAccess, c *config.Config, err error) {
	here := agentsHere(env)
	if len(here) == 0 || env.Getenv("BONITO_TOKEN") != "" {
		return "", a, nil, nil
	}
	if c, err = config.Load(env.Getenv); err != nil {
		return "", a, nil, err
	}
	ended := ""
	for _, client := range here {
		switch a, err = loadAccess(c, client); {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return "", a, nil, err
		case a.Server.Token == "":
			ended = client
		default:
			return client, a, c, nil
		}
		// It may be connected under other names only.
		named, err := namedAccess(c, client)
		if err != nil {
			return "", a, nil, err
		}
		var names []string
		for _, key := range named {
			one, err := loadAccess(c, key)
			if err != nil {
				return "", a, nil, err
			}
			if one.Server.Token == "" {
				ended = key
				continue
			}
			agent, a, names = key, one, append(names, strings.TrimPrefix(key, client+"."))
		}
		if len(names) > 1 {
			return "", agentAccess{}, nil, fmt.Errorf("This agent is connected under several names (%s), and its shell cannot tell which one it is using. Use the Bonito tools instead.", strings.Join(names, ", "))
		}
		if len(names) == 1 {
			return agent, a, c, nil
		}
	}
	if ended != "" {
		return "", a, nil, fmt.Errorf("This agent was disconnected. %s", reconnectHint(ended))
	}
	return "", agentAccess{}, nil, nil
}

// namedAccess lists the saved accesses of a client that have a name of their own.
func namedAccess(c *config.Config, client string) ([]string, error) {
	files, err := os.ReadDir(filepath.Join(c.Dir(), "agents"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var keys []string
	for _, file := range files {
		if key, ok := strings.CutSuffix(file.Name(), ".json"); ok && strings.HasPrefix(key, client+".") {
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// forPeople reports whether a command gives access, or acts with all that the
// person at this computer may do.
func forPeople(command string, args []string) bool {
	if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		return false
	}
	group, _, _ := strings.Cut(command, " ")
	switch group {
	case "relay", "relay-connect", "relay-service", "admin", "disconnect", "down", "follow", "invite", "join", "login", "logout", "member", "move", "open", "person", "share", "token", "use":
		return true
	case "connect":
		return command != "connect" || len(args) > 0
	case "drive":
		return command != "drive" && command != "drive list"
	}
	return false
}

// noAgent refuses in the shell of an agent that a person connected.
func noAgent(env Env) error {
	agent, _, _, err := connectedAgent(env)
	if err == nil && agent != "" {
		err = api.Errorf(api.CodeForbidden, "A person has to do this, and %s is running this command. Ask them to run it in a terminal of their own.", agent)
	}
	return err
}

// openAsCaller is openAccount with the access of the agent that runs the
// command, if there is one.
func openAsCaller(ctx context.Context, env Env, server string) (api.Account, config.Server, error) {
	agent, a, c, err := connectedAgent(env)
	if err != nil {
		return nil, config.Server{}, err
	}
	if agent == "" {
		return openAccount(ctx, env, server)
	}
	s := a.current(c)
	return dial(s, session(env)), s, nil
}

// findAsCaller is findDrive with the access of the agent that runs the command,
// if there is one.
func findAsCaller(ctx context.Context, env Env, name string) (api.Account, api.DriveInfo, error) {
	agent, a, c, err := connectedAgent(env)
	if err != nil {
		return nil, api.DriveInfo{}, err
	}
	if agent == "" {
		return findDrive(ctx, env, name)
	}
	c.Use(a.current(c))
	account, info, err := chooseDrive(ctx, env, c, name)
	if err != nil && name != "" {
		client, entry, named := strings.Cut(agent, ".")
		if named {
			client += " --name " + entry
		}
		err = fmt.Errorf("%w This is what %s was connected to. A person can change that with bonito connect %s.", err, agent, client)
	}
	return account, info, err
}
