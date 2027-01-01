package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/connect"
)

func init() {
	register(Command{Name: "connect", Summary: "Let a coding agent on this computer use a drive", Run: connectAgent})
	register(Command{Name: "disconnect", Summary: "Take a drive away from a coding agent", Run: disconnectAgent})
}

func machine(env Env) connect.Machine {
	home := env.Getenv("HOME")
	if runtime.GOOS == "windows" {
		home = env.Getenv("USERPROFILE")
	}
	return connect.Machine{Home: home, OS: runtime.GOOS, Getenv: env.Getenv}
}

const defaultEntry = "bonito"

// accessName is what the entry for a client goes by in our own files.
func accessName(client connect.Client, name string) string {
	if name == defaultEntry {
		return client.ID
	}
	return client.ID + "." + name
}

func connectAgent(ctx context.Context, env Env, args []string) error {
	set := flags("connect")
	drive := set.String("drive", "", "the `drive` it may use")
	folder := set.String("folder", "", "limit it to this `folder` of the drive")
	readOnly := set.Bool("read-only", false, "let it read but not change files")
	autoDraft := set.Bool("auto-draft", false, "start a fresh draft on the first tool call of each MCP process")
	name := set.String("name", defaultEntry, "`name` of the entry; use another one for a second drive")
	noSkill := set.Bool("no-skill", false, "do not add the short guide on how to use the drive")
	address := set.String("url", "", "`address` of the server, with --token, instead of your own sign-in")
	token := set.String("token", "", "a `token` made for this agent")
	insecure := set.Bool("insecure", false, "allow http:// to another computer")
	dry := set.Bool("dry-run", false, "only show what would change")
	yes := set.Bool("yes", false, "do not ask")
	asJSON := set.Bool("json", false, "without an agent: print the list as JSON")
	rest, ok, err := parse(env, set, args, "connect [AGENT] [options]", -1)
	if !ok {
		return err
	}
	asked, empty := map[string]bool{}, ""
	set.Visit(func(f *flag.Flag) {
		asked[f.Name] = true
		if f.Value.String() == "" {
			empty = f.Name
		}
	})
	scoped := asked["drive"] || asked["folder"] || asked["read-only"]
	switch {
	case empty != "":
		return Usagef("--%s is empty.", empty)
	case len(rest) == 0:
		return listAgents(env, *asJSON)
	case len(rest) > 1:
		return Usagef("type it as: bonito connect [AGENT] [options]")
	case (*address == "") != (*token == ""):
		return Usagef("--url and --token go together.")
	case *token != "" && scoped:
		return Usagef("the token already says what it may use. Leave out --drive, --folder and --read-only.")
	}
	client, err := connect.Find(rest[0])
	if err != nil {
		return Usagef("%s.", err)
	}
	c, err := config.Load(env.Getenv)
	if err != nil {
		return err
	}
	key := accessName(client, *name)
	if _, err := accessFile(c, key); err != nil {
		return err
	}
	had, err := loadAccess(c, key)
	if err != nil && !isMissing(err) {
		return err
	}
	known := err == nil
	if !asked["auto-draft"] {
		*autoDraft = had.AutoDraft
	}
	connected := known && had.Server.Token != ""
	if asked["folder"] {
		p := &drivePicker{env: env, command: "connect", drive: drive}
		if err := p.cut(ctx, folder); err != nil {
			return err
		}
		asked["drive"] = *drive != ""
	}

	entry, err := ourselves(env, key)
	if err != nil {
		return err
	}
	entry.Name = *name
	m := machine(env)
	plan, err := client.Connect(m, entry, !*noSkill)
	if err != nil {
		return err
	}

	// Decide on the access before asking, and make it after.
	access := had
	var grant func() error
	switch {
	case *token != "":
		s, err := given(ctx, env, *address, *token, *insecure)
		if err != nil {
			return err
		}
		access = agentAccess{Server: s, Given: true}
		if own, ok := knownServer(c, s.URL, s.Fingerprint); ok {
			access.Server.Name, access.Owner = own.Name, tokenSum(own.Token)
		}
		if err := access.look(ctx, env); err != nil {
			return err
		}
	case connected && !scoped && had.works(ctx, env, c):
	default:
		// What was not asked for stays as it was, so that nothing gets wider unseen.
		if known && !asked["drive"] {
			if *drive = had.Server.Drive; had.Server.Name != "" {
				*drive = had.Server.Name + "/" + had.Server.Drive
			}
		}
		if known && !asked["read-only"] {
			*readOnly = !had.Write
		}
		server, info, account, err := pickDrive(ctx, env, *drive)
		if err != nil {
			return err
		}
		if known && !asked["folder"] && info.ID == had.Server.Drive {
			*folder = had.Folder
		}
		owner := tokenSum(server.Token)
		server.Drive = info.ID
		access = agentAccess{Server: server, Owner: owner, Folder: strings.Trim(*folder, "/"), Write: info.Write && !*readOnly}
		grant = func() error {
			// An answer that Ctrl-C cut off could hide a token that works.
			ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer stop()
			made, err := account.CreateToken(ctx, api.TokenRequest{Label: client.Name, Kind: api.AgentToken,
				Grants: []api.Grant{{Drive: info.ID, Folder: access.Folder, Write: access.Write}}})
			if api.CodeOf(err) == api.CodeUnavailable && err != nil {
				return fmt.Errorf("%s If bonito token list shows a new one for %s, revoke it.", clean(message(err)), client.Name)
			}
			if err != nil {
				return err
			}
			access.Server.Token, access.TokenID = made.Secret, made.Info.ID
			return nil
		}
		what := clean(called(info))
		if access.Folder != "" {
			what += "/" + clean(access.Folder)
		}
		can := "read and change"
		if !access.Write {
			can = "read"
		}
		fmt.Fprintf(env.Stderr, "%s will be able to %s %s, with its own token.\n", client.Name, can, what)
		if access.Folder != "" || !access.Write {
			fmt.Fprintf(env.Stderr, "This limits its Bonito tools, not what it does in a folder that shows the drive on this computer. For a folder of its own, with the same limits: bonito mount --as %s\n", key)
		}
	}
	access.AutoDraft = *autoDraft
	if access.AutoDraft {
		if !access.Write || strings.HasPrefix(access.Server.Drive, "dft_") {
			return Usagef("--auto-draft needs write access to a drive or folder. Use --auto-draft=false for read-only access or an existing draft.")
		}
		fmt.Fprintln(env.Stderr, "Each new MCP process starts a separate draft at its first tool call. Restart the agent for each task. This only routes MCP tools. The token and mounted folders keep their usual access.")
	} else if had.AutoDraft {
		fmt.Fprintln(env.Stderr, "New MCP sessions will use the selected drive directly.")
	}
	same := connected && grant == nil && access == had
	if len(plan.Changes) == 0 && same {
		fmt.Fprintf(env.Stdout, "%s is already connected.\n", client.Name)
		if plan.KeptSkillNote != "" {
			fmt.Fprintln(env.Stderr, clean(plan.KeptSkillNote))
		}
		return nil
	}
	if !client.Installed(m) {
		fmt.Fprintf(env.Stderr, "%s does not seem to be on this computer yet.\n", client.Name)
	}
	if len(plan.Changes) > 0 {
		fmt.Fprintf(env.Stderr, "These settings change:\n\n%s\n", cleanLines(plan.Diff()))
	}
	if *dry {
		fmt.Fprintln(env.Stderr, "Nothing was changed.")
		return nil
	}
	if ok, err := agreed(ctx, env, *yes, "Go ahead?"); !ok {
		return err
	}

	if grant != nil {
		if err := grant(); err != nil {
			return err
		}
	}
	if err := access.save(c, key); err != nil {
		if grant != nil {
			return errors.Join(err, access.end(ctx, env, c))
		}
		return err
	}
	if err := plan.Apply(); err != nil {
		if known {
			err = errors.Join(err, had.save(c, key))
		} else {
			err = errors.Join(err, forgetAccess(c, key))
		}
		if grant != nil {
			err = errors.Join(err, access.end(ctx, env, c))
		}
		return err
	}
	fmt.Fprintf(env.Stdout, "Connected %s.\n", client.Name)
	for _, note := range plan.Notes {
		fmt.Fprintln(env.Stderr, clean(note))
	}
	if known && had.TokenID != access.TokenID {
		if err := had.end(ctx, env, c); err != nil {
			fmt.Fprintln(env.Stderr, clean(err.Error()))
		}
	}
	return nil
}

// pickDrive is findDrive that also says which server the drive is on.
func pickDrive(ctx context.Context, env Env, name string) (config.Server, api.DriveInfo, api.Account, error) {
	account, info, err := findDrive(ctx, env, name)
	if err != nil {
		return config.Server{}, info, nil, err
	}
	c, err := config.Load(env.Getenv)
	if err != nil {
		return config.Server{}, info, nil, err
	}
	server, _, err := c.Pick(name)
	return server, info, account, err
}

// ourselves is how an agent starts this program.
func ourselves(env Env, key string) (connect.Server, error) {
	path, err := os.Executable()
	if err != nil {
		return connect.Server{}, err
	}
	// The name in PATH stays when an update moves the program itself.
	if named, err := exec.LookPath("bonito"); err == nil && sameFile(named, path) {
		if path, err = filepath.Abs(named); err != nil {
			return connect.Server{}, err
		}
	}
	s := connect.Server{Command: path, Args: []string{"mcp", "--agent", key}}
	// Agents pass on few variables, so those that say where our files are go along.
	for _, k := range []string{"BONITO_HOME", "XDG_CONFIG_HOME"} {
		v := env.Getenv(k)
		if v == "" || k == "XDG_CONFIG_HOME" && (s.Env != nil || runtime.GOOS == "darwin" || runtime.GOOS == "windows") {
			continue
		}
		if v, err = filepath.Abs(v); err != nil {
			return s, err
		}
		s.Env = map[string]string{k: v}
	}
	return s, nil
}

func sameFile(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

// given is the server that --url and --token name.
func given(ctx context.Context, env Env, address, token string, insecure bool) (config.Server, error) {
	var none config.Server
	u, err := url.Parse(strings.TrimRight(address, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return none, Usagef("--url looks like https://host:port.")
	}
	s := config.Server{URL: baseURL(u), Token: token, Drive: u.Query().Get("drive")}
	if !insecure && unencrypted(s.URL) {
		return none, errors.New("http:// is not encrypted, so others on the network could read your files. Use https://, or add --insecure.")
	}
	if u.Scheme == "https" {
		if s.Fingerprint, err = pin(ctx, env, s.URL, ""); err != nil {
			return none, err
		}
	}
	return s, nil
}

// baseURL also takes the address of the MCP server.
func baseURL(u *url.URL) string {
	return u.Scheme + "://" + u.Host + strings.TrimRight(strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/mcp"), "/")
}

// look checks a token that someone else made, and finds its drive.
func (a *agentAccess) look(ctx context.Context, env Env) error {
	account := dial(a.Server, session(env))
	me, err := account.Me(ctx)
	if api.CodeOf(err) == api.CodeUnauthorized && err != nil {
		return api.Errorf(api.CodeUnauthorized, "The server does not accept that token. Copy it again, or make a new one.")
	}
	if err != nil {
		return err
	}
	if me.Token.Kind == api.DeviceToken {
		return errors.New("That token is for a computer and can do all you can. Make one for the agent.")
	}
	a.TokenID = me.Token.ID
	drives, err := account.Drives(ctx)
	if err != nil {
		return err
	}
	if err := oneCalled(ctx, account, drives, a.Server.Drive); err != nil {
		return err
	}
	var names []string
	for _, d := range drives {
		if len(drives) == 1 || a.Server.Drive != "" && (d.ID == a.Server.Drive || d.Name == a.Server.Drive) {
			a.Server.Drive, a.Folder, a.Write = d.ID, d.Prefix, d.Write
			return nil
		}
		names = append(names, clean(d.Name))
	}
	if len(drives) == 0 {
		return errors.New("That token has no drive.")
	}
	return fmt.Errorf("That token has several drives: %s. Add ?drive=NAME to the address.", strings.Join(names, ", "))
}

func (a agentAccess) works(ctx context.Context, env Env, c *config.Config) bool {
	d, err := dial(a.current(c), session(env)).Open(ctx, a.Server.Drive)
	if err == nil {
		_, err = d.Info(ctx)
	}
	return err == nil
}

// end revokes the token, with this person's own sign-in to the same server.
func (a agentAccess) end(ctx context.Context, env Env, c *config.Config) error {
	if a.TokenID == "" {
		return nil
	}
	if a.Given {
		return fmt.Errorf("The token you gave it still works. To end it: bonito token revoke %s", clean(a.TokenID))
	}
	ctx = context.WithoutCancel(ctx)
	at := a.current(c)
	own, ok := knownServer(c, at.URL, at.Fingerprint)
	err := errors.New("This computer is not signed in to its server.")
	if ok {
		ctx, stop := context.WithTimeout(ctx, 15*time.Second)
		defer stop()
		if _, err = dial(own, session(env)).RevokeToken(ctx, a.TokenID); err == nil || api.CodeOf(err) == api.CodeNotFound {
			return nil
		}
	}
	return fmt.Errorf("Its token still works, as it could not be revoked: %s Later, run bonito disconnect again, or bonito token revoke %s.", clean(message(err)), clean(a.TokenID))
}

// agreed asks unless --yes was given. When it is false the command returns err.
func agreed(ctx context.Context, env Env, yes bool, question string) (bool, error) {
	if yes {
		return true, nil
	}
	if !isTerminal(env.Stdin) {
		return false, errors.New("Nothing was changed. Add --yes to go ahead without being asked.")
	}
	ok, err := ask(ctx, env, question)
	if err == nil && !ok {
		err = errors.New("Nothing was changed.")
	}
	return ok, err
}

func cleanLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = clean(strings.ReplaceAll(line, "\t", "    "))
	}
	return strings.Join(lines, "\n")
}

func disconnectAgent(ctx context.Context, env Env, args []string) error {
	set := flags("disconnect")
	name := set.String("name", defaultEntry, "`name` of the entry")
	dry := set.Bool("dry-run", false, "only show what would change")
	yes := set.Bool("yes", false, "do not ask")
	rest, ok, err := parse(env, set, args, "disconnect AGENT [options]", 1)
	if !ok {
		return err
	}
	client, err := connect.Find(rest[0])
	if err != nil {
		return Usagef("%s.", err)
	}
	c, err := config.Load(savedOnly(env))
	if err != nil {
		return err
	}
	key := accessName(client, *name)
	had, err := loadAccess(c, key)
	known, damaged := err == nil, errors.Is(err, errDamaged)
	if err != nil && !isMissing(err) && !damaged {
		return err
	}
	plan, err := client.Disconnect(machine(env), *name)
	if err != nil {
		return err
	}
	if len(plan.Changes) == 0 && !known && !damaged {
		fmt.Fprintf(env.Stdout, "%s is not connected.\n", client.Name)
		return nil
	}
	if len(plan.Changes) > 0 {
		fmt.Fprintf(env.Stderr, "This is taken out:\n\n%s\n", cleanLines(plan.Diff()))
	}
	if *dry {
		fmt.Fprintln(env.Stderr, "Nothing was changed.")
		return nil
	}
	if ok, err := agreed(ctx, env, *yes, "Go ahead?"); !ok {
		return err
	}
	if err := plan.Apply(); err != nil {
		return err
	}
	// The secret goes first. What is left says which token to end, should that
	// have to wait for the next try.
	left := had
	left.Server.Token = ""
	if known {
		if err := left.save(c, key); err != nil {
			return err
		}
	}
	fmt.Fprintf(env.Stdout, "Disconnected %s.\n", client.Name)
	for _, note := range plan.Notes {
		fmt.Fprintln(env.Stderr, clean(note))
	}
	if damaged {
		err = fmt.Errorf("What was saved about its token is damaged. Look for %s in bonito token list and revoke it.", client.Name)
		return errors.Join(forgetAccess(c, key), err)
	}
	err = left.end(ctx, env, c)
	if err == nil && had.TokenID != "" {
		if own, ok := knownServer(c, had.current(c).URL, had.current(c).Fingerprint); ok {
			sayLate(env, api.Server{Shared: sharesHere(env, own.URL)})
		}
	}
	if err == nil || left.Given {
		if err != nil {
			fmt.Fprintln(env.Stderr, err)
		}
		return forgetAccess(c, key)
	}
	return err
}

func isMissing(err error) bool { return errors.Is(err, fs.ErrNotExist) }

type agentRow struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
	Connected bool   `json:"connected"`
}

func listAgents(env Env, asJSON bool) error {
	c, err := config.Load(savedOnly(env))
	if err != nil {
		return err
	}
	saved, err := os.ReadDir(filepath.Join(c.Dir(), "agents"))
	if err != nil && !isMissing(err) {
		return err
	}
	m := machine(env)
	var list []agentRow
	rows := [][]string{}
	for _, client := range connect.Clients() {
		row := agentRow{ID: client.ID, Name: client.Name, Installed: client.Installed(m)}
		for _, file := range saved {
			key, ok := strings.CutSuffix(file.Name(), ".json")
			if !ok || key != client.ID && !strings.HasPrefix(key, client.ID+".") {
				continue
			}
			a, err := loadAccess(c, key)
			if err != nil && !errors.Is(err, errDamaged) {
				return err
			}
			row.Connected = row.Connected || a.Server.Token != ""
		}
		state := "not found here"
		switch {
		case row.Connected:
			state = "connected"
		case row.Installed:
			state = "ready to connect"
		}
		list = append(list, row)
		rows = append(rows, []string{row.ID, row.Name, state})
	}
	if asJSON {
		return printJSON(env.Stdout, list)
	}
	if err := table(env.Stdout, []string{"AGENT", "NAME", "STATE"}, rows); err != nil {
		return err
	}
	fmt.Fprintln(env.Stderr, "\nRun bonito connect AGENT, or bonito connect sandbox for one that runs elsewhere.")
	return nil
}
