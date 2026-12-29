package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/mcp"
)

func init() {
	register(Command{Name: "mcp", Summary: "Serve a drive to one agent over stdin and stdout", Run: serveMCP})
}

func serveMCP(ctx context.Context, env Env, args []string) error {
	fs := flags("mcp")
	agent := fs.String("agent", "", "use the access bonito connect made for this `agent`")
	drive := fs.String("drive", "", "the `drive` to serve")
	if _, ok, err := parse(env, fs, args, "mcp [--agent NAME | --drive DRIVE]", 0); !ok {
		return err
	}
	if *agent != "" && *drive != "" {
		return Usagef("--agent already says which drive. Leave out --drive.")
	}
	if isTerminal(env.Stdin) {
		fmt.Fprintln(env.Stderr, "This is for agents, which start it themselves. Run bonito connect to set one up. Ctrl-C stops it.")
	}
	mcp.Version = Version
	var mu sync.Mutex
	var opened api.Drive
	var log readLog
	reads := func() readLog {
		mu.Lock()
		defer mu.Unlock()
		if log.path == "" && opened != nil {
			ctx, stop := context.WithTimeout(ctx, 5*time.Second)
			defer stop()
			log = readLogOf(ctx, env, *agent, opened)
		}
		return log
	}
	open := func(ctx context.Context) (api.Drive, error) {
		d, err := openFor(ctx, env, *agent, *drive)
		var refused *api.Error
		if err != nil && !errors.As(err, &refused) {
			// The agent only sees errors that are meant to be read.
			err = api.Errorf(api.CodeUnavailable, "%s", clean(err.Error()))
		}
		if err == nil {
			mu.Lock()
			opened, log = d, readLog{}
			mu.Unlock()
		}
		return d, err
	}
	return mcp.Serve(ctx, nil, env.Stdin, env.Stdout, mcp.WithOpen(open), mcp.WithSession(session(env)),
		mcp.WithReads(func(r ...api.Read) { keepReads(reads().path, r...) }, func() []api.Read { return reads().all() }))
}

func openFor(ctx context.Context, env Env, agent, drive string) (api.Drive, error) {
	if agent == "" {
		return openDrive(ctx, env, drive)
	}
	c, err := config.Load(savedOnly(env))
	if err != nil {
		return nil, err
	}
	a, err := loadAccess(c, agent)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("This agent is no longer connected. %s", reconnectHint(agent))
	}
	if err != nil {
		return nil, err
	}
	if a.Server.Token == "" {
		return nil, fmt.Errorf("This agent was disconnected. %s", reconnectHint(agent))
	}
	account := dial(a.current(c), session(env))
	if a.Server.Drive != "" {
		return account.Open(ctx, a.Server.Drive)
	}
	drives, err := account.Drives(ctx)
	if err != nil {
		return nil, err
	}
	if len(drives) != 1 {
		return nil, errors.New("This access covers no drive or several. Connect the agent again with --drive NAME.")
	}
	return account.Open(ctx, drives[0].ID)
}

// A named access is stored as client.name, but connect takes two arguments.
func reconnectHint(agent string) string {
	client, name, named := strings.Cut(agent, ".")
	if named {
		return fmt.Sprintf("Ask the user to run bonito connect %s --name %s, with the intended drive and limits, then start the agent again.", clean(client), clean(name))
	}
	return fmt.Sprintf("Run bonito connect %s, then start the agent again.", clean(agent))
}

// savedOnly hides the variables that stand for a sign-in, so that an agent
// started from a shell that has them still uses its own.
func savedOnly(env Env) func(string) string {
	return func(name string) string {
		switch name {
		case "BONITO_URL", "BONITO_TOKEN", "BONITO_DRIVE":
			return ""
		}
		return env.Getenv(name)
	}
}

func tokenSum(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// agentAccess is what one connected agent may use. It is kept here, readable
// only by this user, so that no token is in the agent's own settings.
type agentAccess struct {
	Server  config.Server `json:"server"` // Drive is an id
	TokenID string        `json:"token_id,omitempty"`
	Given   bool          `json:"given,omitempty"` // the person brought the token, so it is theirs to end
	Owner   string        `json:"owner,omitempty"` // sum of the person's own token for the server
	Folder  string        `json:"folder,omitempty"`
	Write   bool          `json:"write,omitempty"`
}

var errDamaged = errors.New("damaged")

func accessFile(c *config.Config, agent string) (string, error) {
	if c.Dir() == "" {
		return "", errors.New("Cannot find the config folder. Set BONITO_HOME to a folder.")
	}
	if agent == "" || strings.Trim(agent, "abcdefghijklmnopqrstuvwxyz0123456789-_.") != "" || strings.ContainsAny(agent, `/\`) {
		return "", Usagef("%q is not the name of an agent. Run bonito connect to see them.", clean(agent))
	}
	return filepath.Join(c.Dir(), "agents", agent+".json"), nil
}

func loadAccess(c *config.Config, agent string) (agentAccess, error) {
	var a agentAccess
	path, err := accessFile(c, agent)
	if err != nil {
		return a, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return a, err
	}
	if err := json.Unmarshal(data, &a); err != nil {
		return a, fmt.Errorf("%s is %w. Run bonito disconnect for this agent, then connect it again.", path, errDamaged)
	}
	return a, nil
}

func (a agentAccess) save(c *config.Config, agent string) error {
	path, err := accessFile(c, agent)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".new-*") // made 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(data, '\n'))
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func forgetAccess(c *config.Config, agent string) error {
	path, err := accessFile(c, agent)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	os.Remove(filepath.Dir(path)) // works only when it is empty
	return nil
}

// current is where the server is now. A server on this computer may have moved
// to another port, and one with its own certificate to another address, which
// only the saved sign-in is told. That it is the same server shows in the
// person's own token or the certificate, not in its name or address.
func (a agentAccess) current(c *config.Config) config.Server {
	s := a.Server
	for _, o := range c.Servers {
		same := a.Owner != "" && a.Owner == tokenSum(o.Token) && o.Fingerprint == "" && onThisComputer(s.URL) && onThisComputer(o.URL)
		if s.Fingerprint != "" {
			same = strings.EqualFold(o.Fingerprint, s.Fingerprint)
		}
		if same {
			s.URL = o.URL
			break
		}
	}
	return s
}
