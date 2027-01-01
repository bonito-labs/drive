package cli

import (
	"context"
	"crypto/rand"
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
	autoDraft := fs.Bool("auto-draft", false, "work in a fresh draft for this MCP process")
	if _, ok, err := parse(env, fs, args, "mcp [--agent NAME | --drive DRIVE] [--auto-draft]", 0); !ok {
		return err
	}
	if *agent != "" && *drive != "" {
		return Usagef("--agent already says which drive. Leave out --drive.")
	}
	if isTerminal(env.Stdin) {
		fmt.Fprintln(env.Stderr, "This is for agents, which start it themselves. Run bonito connect to set one up. Ctrl-C stops it.")
	}
	mcp.Version = Version
	var task *mcpTask
	if *agent != "" {
		// Read the local preference without contacting the server. If access
		// changes after startup, openFor must never silently switch to live edits.
		if c, err := config.Load(savedOnly(env)); err == nil {
			if access, err := loadAccess(c, *agent); err == nil && access.AutoDraft {
				*autoDraft = true
			}
		}
	} else if _, access, _, err := connectedAgent(env); err == nil && access.AutoDraft {
		// A plain "bonito mcp" inside a connected agent's shell uses
		// that agent's access too, including its draft preference.
		*autoDraft = true
	}
	if *autoDraft {
		label := *agent
		if label == "" {
			label = "Agent"
		}
		task = &mcpTask{name: label[:min(len(label), 32)] + " " + time.Now().Format("Jan 02 15-04") + " " + rand.Text()[:8]}
	}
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
		d, err := openFor(ctx, env, *agent, *drive, task)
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
	option := mcp.WithOpen(open)
	if task != nil {
		option = mcp.WithTaskDraft(open)
		defer task.finish(ctx)
	}
	return mcp.Serve(ctx, nil, env.Stdin, env.Stdout, option, mcp.WithSession(session(env)),
		mcp.WithReads(func(r ...api.Read) { keepReads(reads().path, r...) }, func() []api.Read { return reads().all() }))
}

// Serve serializes opens. Keep the generated name across uncertain failures
// and the exact draft ID across reconnects. Never resume a draft by name.
type mcpTask struct {
	name, id, parent string
	cleaner          api.DraftCleaner
}

// Only the account that created this draft may clean it up. The server
// checks for edits atomically. Older or unreachable servers keep the draft.
func (task *mcpTask) finish(ctx context.Context) {
	if task.cleaner == nil || task.id == "" {
		return
	}
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	_ = task.cleaner.DropUnusedDraft(ctx, task.id)
}

func (task *mcpTask) open(ctx context.Context, account api.Account, parent string) (api.Drive, error) {
	if task == nil {
		return account.Open(ctx, parent)
	}
	if task.id == "" {
		drafts, err := draftsOf(account)
		if err != nil {
			return nil, err
		}
		made, err := drafts.CreateDraft(ctx, parent, api.DraftRequest{Name: task.name})
		if err != nil {
			return nil, err
		}
		task.id, task.parent = made.ID, parent
		task.cleaner, _ = account.(api.DraftCleaner)
	}
	if parent != task.parent || task.id == "" {
		return nil, errors.New("The task drive changed. Start a new MCP process.")
	}
	d, err := account.Open(ctx, task.id)
	if err != nil {
		return nil, err
	}
	info, err := d.Info(ctx)
	if err != nil {
		return nil, err
	}
	if info.ID != task.id || info.Draft != parent {
		return nil, errors.New("Cannot open the task draft. Start a new MCP process.")
	}
	return d, nil
}

func openFor(ctx context.Context, env Env, agent, drive string, task *mcpTask) (api.Drive, error) {
	if agent == "" {
		if task == nil {
			if _, access, _, err := connectedAgent(env); err != nil {
				return nil, err
			} else if access.AutoDraft {
				return nil, errors.New("This agent now uses automatic drafts. Start a new MCP process.")
			}
			return openDrive(ctx, env, drive)
		}
		account, info, err := findAsCaller(ctx, env, drive)
		if err != nil {
			return nil, err
		}
		return task.open(ctx, account, info.ID)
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
	if a.AutoDraft && task == nil {
		return nil, errors.New("This agent now uses automatic drafts. Start a new MCP process.")
	}
	account := dial(a.current(c), session(env))
	if a.Server.Drive != "" {
		return task.open(ctx, account, a.Server.Drive)
	}
	drives, err := account.Drives(ctx)
	if err != nil {
		return nil, err
	}
	if len(drives) != 1 {
		return nil, errors.New("This access covers no drive or several. Connect the agent again with --drive NAME.")
	}
	return task.open(ctx, account, drives[0].ID)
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
	Server    config.Server `json:"server"` // Drive is an id
	TokenID   string        `json:"token_id,omitempty"`
	Given     bool          `json:"given,omitempty"` // the person brought the token, so it is theirs to end
	Owner     string        `json:"owner,omitempty"` // sum of the person's own token for the server
	Folder    string        `json:"folder,omitempty"`
	Write     bool          `json:"write,omitempty"`
	AutoDraft bool          `json:"auto_draft,omitempty"`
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
			s.MoveTo(o.URL)
			break
		}
	}
	return s
}
