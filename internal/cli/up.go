package cli

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/server"
	"github.com/bonito-labs/drive/internal/store"
)

// mountDrive shows a drive, named server/drive, as a folder of this computer.
var mountDrive = showFolder

// showFolder does what bonito mount DRIVE does, or finds it done. Only the first
// time it says what in the drive agents or programs follow.
func showFolder(ctx context.Context, env Env, drive string) (mountState, error) {
	r, err := planMount(ctx, env, drive, "")
	if err != nil {
		return mountState{}, err
	}
	if live, ok := r.live(ctx); ok {
		keepMount(r.state)
		live.Steering = nil
		return live, nil
	}
	_, before := os.Stat(filepath.Join(r.state, mountFile))
	live, err := spawnMount(ctx, env, r)
	if before == nil {
		live.Steering = nil
	}
	return live, err
}

// canMount is whether bonito mount works on this system at all.
const canMount = runtime.GOOS == "darwin" || runtime.GOOS == "linux"

// noFolder says in one line why a drive has no folder, which is no reason for
// up or join to fail.
func noFolder(env Env, err error) string {
	why := strings.TrimRight(strings.Join(strings.Fields(clean(message(err))), " "), ".")
	if !canMount {
		return why + "."
	}
	return why + ". To try again: " + self(env) + " mount"
}

var executable = os.Executable

// self is how to type this program in a shell: bonito when the PATH finds it,
// and else the whole path, so that a printed line works as pasted.
func self(env Env) string {
	exe, err := executable()
	if err != nil || strings.TrimSuffix(filepath.Base(exe), ".exe") != "bonito" {
		return "bonito"
	}
	ours, err := os.Stat(exe)
	if err != nil {
		return "bonito"
	}
	for _, dir := range filepath.SplitList(env.Getenv("PATH")) {
		if found, err := os.Stat(filepath.Join(dir, filepath.Base(exe))); err == nil {
			if os.SameFile(ours, found) {
				return "bonito"
			}
			break
		}
	}
	if runtime.GOOS == "windows" {
		// PowerShell needs the call operator before a quoted path. It
		// recognizes typographic single quotes as delimiters too.
		escape := strings.NewReplacer("'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019",
			"\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b")
		return "& '" + escape.Replace(clean(exe)) + "'"
	}
	return quote(exe)
}

// printNext lists what to type next. mount is left out once there is a folder.
func printNext(env Env, mount bool, steps [][2]string) {
	program := self(env)
	fmt.Fprint(env.Stdout, "\nNext:\n")
	width := len(program) + 14
	for _, step := range steps {
		if mount && canMount || step[0] != "mount" {
			fmt.Fprintf(env.Stdout, "  %-*s %s\n", width, program+" "+step[0], step[1])
		}
	}
}

const (
	logFile   = "server.log"
	maxLog    = 10 << 20
	startWait = 10 * time.Second
)

func init() {
	register(Command{Name: "up", Summary: "Start your drive on this computer", Run: up})
}

type upResult struct {
	Started  bool   `json:"started"`
	URL      string `json:"url"`
	Data     string `json:"data"`
	Server   string `json:"server"`
	Drive    string `json:"drive"`
	Folder   string `json:"folder,omitempty"`
	NoFolder string `json:"folder_problem,omitempty"`

	ServerInstance string        `json:"server_instance,omitempty"`
	MountInstance  string        `json:"mount_instance,omitempty"`
	Steering       *steeringNote `json:"steering,omitempty"`

	Domain  string `json:"domain,omitempty"`
	Command string `json:"command,omitempty"` // signs another computer in as the owner
	Problem string `json:"problem,omitempty"`
	AtLogin bool   `json:"at_login"`
	Role    string `json:"role,omitempty"` // when it is not a leader, and has no drives to show

	Sharing      *shareState  `json:"sharing,omitempty"`
	RelayProblem string       `json:"relay_problem,omitempty"`
	Cloud        *cloud.State `json:"cloud,omitempty"` // when the drives are shared with other computers
}

type upOptions struct {
	domain, data, name, drive, listen string
	asJSON                            bool
}

func up(ctx context.Context, env Env, args []string) error {
	fs := flags("up")
	hosted := fs.Bool("hosted", false, "use the hosted relay saved by bonito relay-connect for this run")
	relayFile := fs.String("relay", "", relayHelp)
	rememberRelay := fs.Bool("remember-relay", false, rememberRelayHelp)
	data := fs.String("data", "", "`FOLDER` that holds the drives (default: the Bonito folder of this computer)")
	name := fs.String("name", "", "`NAME` people see for this server (default: this computer's name)")
	drive := fs.String("drive", "", "`NAME` of the drive to use, made if there is none (default: Drive)")
	listen := fs.String("listen", "", "`ADDRESS` to listen on, on this computer only (default: the last one, or 127.0.0.1:7420)")
	asJSON := fs.Bool("json", false, "print JSON")
	domain := fs.String("domain", "", domainHelp)
	login := addLoginFlags(fs)
	if _, ok, err := parse(env, fs, args, "up [options]", 0); !ok {
		return err
	}
	if err := selectRelay(env, *hosted, relayFile); err != nil {
		return err
	}
	if *rememberRelay && *relayFile == "" {
		return Usagef("--remember-relay requires --hosted or --relay.")
	}
	if err := login.check(); err != nil {
		return err
	}
	if *relayFile != "" {
		if *domain != "" || *data == "" && managed() {
			return Usagef("--relay requires a local server without a public domain.")
		}
		abs, err := filepath.Abs(*relayFile)
		if err != nil {
			return err
		}
		*relayFile = abs
		if _, err := server.ReadRelay(abs); err != nil {
			return err
		}
	}
	if err := checkDomain(domain); err != nil {
		return err
	}
	if handled, err := serviceUp(ctx, env, upOptions{*domain, *data, *name, *drive, *listen, *asJSON}); handled || err != nil {
		if err == nil && *login.on {
			fmt.Fprintln(env.Stderr, "The service already starts when the computer starts.")
		}
		return err
	}
	dir, err := dataFolder(env, *data)
	if err != nil {
		return err
	}
	if err := checkFirstDrive(dir, cmp.Or(*drive, "Drive")); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Two at once: the second waits, then finds the first one's server.
	lock, err := waitLock(filepath.Join(dir, "up.lock"))
	if err != nil {
		return fmt.Errorf("Cannot lock %s: %w", dir, err)
	}
	defer lock.Close()

	run, ok := running(ctx, dir)
	if ok && *relayFile != "" {
		return errors.New("A server is already running. Run bonito down before starting it with --relay.")
	}
	home, err := configDir(env)
	if err != nil {
		return err
	}
	if err := changeAutostart(home, func(s *autostart) { s.Server, s.Down = dir, false }); err != nil {
		return err
	}
	result := upResult{Data: dir}
	if !ok {
		var childPID int
		options := []string{"--name", *name, "--drive", *drive, "--listen", *listen, "--domain", *domain, "--relay", *relayFile}
		if *rememberRelay {
			options = append(options, "--remember-relay", "true")
		}
		if run, err = startWithPID(ctx, env, dir, &childPID, options...); err != nil {
			return err
		}
		// A separate serve can win the race to answer in this folder.
		result.Started = run.PID == childPID
		if *relayFile != "" && !result.Started {
			return errors.New("Another server started first. Run bonito down before starting it with --relay.")
		}
		if result.Started {
			result.ServerInstance = run.Instance
		}
	}
	result.URL, result.RelayProblem = run.URL, run.RelayProblem

	if state := serverState(ctx, dir, run.URL); state != nil {
		if state.Role != server.Leader {
			return upOther(env, result, *state, *asJSON)
		}
		result.Cloud = state.Cloud
		if state.Relay {
			result.Sharing = &shareState{
				Relay: true, RelayConnected: state.RelayConnected, RelayRemembered: state.RelayRemembered,
				Share: state.RelayConnected || state.RelayPending, URL: state.URL,
			}
		}
	}

	saved, account, err := accountHere(ctx, env, dir, run.URL)
	if err != nil {
		return err
	}
	drives, err := account.Drives(ctx)
	if err != nil {
		return err
	}
	wanted := cmp.Or(*drive, saved.Drive)
	if err := oneCalled(ctx, account, drives, wanted); err != nil {
		return err
	}
	i := slices.IndexFunc(drives, func(d api.DriveInfo) bool { return d.Name == wanted || d.ID == wanted })
	var used api.DriveInfo
	switch {
	case i >= 0:
		used = drives[i]
	case *drive == "" && len(drives) > 0:
		used = drives[0]
	default:
		if used, err = account.CreateDrive(ctx, cmp.Or(*drive, "Drive")); err != nil {
			return err
		}
	}
	result.Server, result.Drive = saved.Name, kept(drives, used)
	if *domain != "" && *domain != server.NoDomain {
		state, err := serverShare(ctx, saved, nil)
		if err != nil {
			return err
		}
		if state.URL != "https://"+*domain {
			return fmt.Errorf("A server is already running without https://%s. Run bonito down, then this again.", *domain)
		}
		link, err := client.SignInLink(ctx, clientConfig(saved), myTTL)
		if err != nil {
			return err
		}
		if result.Command, err = joinCommand(link.URL, "signin"); err != nil {
			return err
		}
		result.Domain, result.Problem = *domain, server.CertificateProblem(dir)
	}

	if err := config.Update(env.Getenv, func(c *config.Config) error {
		server, _, _ := strings.Cut(c.Default, "/")
		i := slices.IndexFunc(c.Servers, func(s config.Server) bool { return s.Name == server })
		// A default left by an earlier server at this address leads nowhere now.
		replace := *drive != "" || i < 0 || server != saved.Name && c.Servers[i].URL == saved.URL
		if i := slices.IndexFunc(c.Servers, func(s config.Server) bool { return s.Name == saved.Name }); i >= 0 {
			if c.Servers[i].Drive == "" || *drive != "" {
				c.Servers[i].Drive = used.Name
			}
		}
		if replace {
			c.Default = saved.Name + "/" + used.Name
		}
		return nil
	}); err != nil {
		return err
	}
	if mountDrive != nil {
		live, err := mountDrive(ctx, env, saved.Name+"/"+used.Name)
		result.Folder, result.Steering, result.MountInstance = live.Folder, live.Steering, live.Instance
		if err != nil {
			if ctx.Err() != nil {
				return err
			}
			result.NoFolder = noFolder(env, err)
		}
	}

	// Nothing below touches the server, and the login job must not wait for an answer.
	lock.Close()
	if *asJSON {
		if err := login.apply(ctx, env, true); err != nil {
			return err
		}
		result.AtLogin = readAutostart(home).on()
		return printJSON(env.Stdout, result)
	}
	state := "already running"
	if result.Started {
		state = "running"
	}
	fmt.Fprintf(env.Stdout, "Bonito is %s at %s\nDrive: %s\nData:  %s\n", state, clean(result.URL), clean(result.Drive), clean(dir))
	printCloud(env.Stdout, result.Cloud)
	if result.RelayProblem != "" {
		fmt.Fprintln(env.Stdout, clean(result.RelayProblem))
	}
	if share := result.Sharing; share != nil && share.Share {
		if share.relayPending() {
			fmt.Fprintln(env.Stdout, pendingRelay)
		} else {
			fmt.Fprintln(env.Stdout, "Bonito relay connected. Use bonito invite --me to add another computer.")
		}
		if share.RelayRemembered {
			fmt.Fprintln(env.Stdout, "The relay will reconnect whenever this server starts. To stop sharing, run bonito share off.")
		} else {
			fmt.Fprintln(env.Stdout, "Sharing lasts for this run. To stop sharing, run bonito share off.")
		}
	}
	if result.Folder != "" {
		fmt.Fprintf(env.Stdout, "Folder: %s\n", clean(result.Folder))
	}
	result.Steering.tell(env, saved.Name+"/"+used.Name)
	if result.NoFolder != "" {
		fmt.Fprintf(env.Stdout, "No folder: %s\n", result.NoFolder)
	}
	if result.Domain != "" {
		fmt.Fprintf(env.Stdout, "Also:  https://%s\n\n", result.Domain)
		if !readAutostart(home).on() && !*login.on {
			fmt.Fprintln(env.Stdout, "It does not come back after this computer restarts by itself: bonito up --login changes that.")
		}
		if result.Problem != "" {
			fmt.Fprintf(env.Stdout, "Not ready: %s\n", clean(result.Problem))
		}
		fmt.Fprintf(env.Stdout, "Paste this on your other computer to be signed in there as the owner. It works once, for 1h:\n\n  %s\n", result.Command)
	}
	other := [2]string{"invite --me", "add your other computer"}
	if result.Cloud != nil {
		other = [2]string{"cloud status", "see if this computer is up to date with your others"}
	}
	steps := [][2]string{{"open", "see your files in the browser"}, {"mount", "see them as a folder"}}
	if result.Sharing != nil && result.Sharing.relayPending() {
		steps = append(steps, [2]string{"reach", "check the relay connection"})
	} else {
		steps = append(steps, [2]string{"invite", "add another person"}, other)
	}
	printNext(env, result.Folder == "", append(steps, [2]string{"connect", "connect an agent"}))
	if err := login.apply(ctx, env, false); err != nil {
		return err
	}
	offerLogin(ctx, env, login, false)
	return nil
}

// upOther is up for a server that has no drives of its own to show, as it keeps
// a copy of another one or has moved.
func upOther(env Env, result upResult, state server.State, asJSON bool) error {
	result.Role = state.Role
	if asJSON {
		return printJSON(env.Stdout, result)
	}
	fmt.Fprintf(env.Stdout, "Bonito is running at %s\nData:  %s\n", clean(result.URL), clean(result.Data))
	printServerHere(env.Stdout, &state)
	return nil
}

// signInFile marks a data folder that no computer is signed in to yet: one that
// admin restore made, or whose first start broke off. The next up signs in.
const signInFile = "restored"

var errNotSignedIn = errors.New("not signed in")

type notSignedIn struct{ url string }

func (e notSignedIn) Error() string {
	return fmt.Sprintf("The server is running at %s, but this computer is not signed in to it. Run bonito admin sign-in.", e.url)
}

func (notSignedIn) Is(target error) bool { return target == errNotSignedIn }

// accountHere is localAccount, which with signInFile first signs in the way
// admin sign-in does: whoever may run up on the data folder may run that too.
func accountHere(ctx context.Context, env Env, dir, url string) (config.Server, api.Account, error) {
	saved, account, err := localAccount(ctx, env, url)
	marker := filepath.Join(dir, signInFile)
	if _, missing := os.Stat(marker); missing != nil {
		return saved, account, err
	}
	if errors.Is(err, errNotSignedIn) {
		s, err := attach(ctx, dir)
		if err != nil {
			return saved, nil, err
		}
		defer s.Close()
		user, _, _, err := signInAs(ctx, env, s, dir, "")
		if err != nil {
			return saved, nil, err
		}
		fmt.Fprintf(env.Stderr, "Signed this computer in as %s.\n", clean(user.Name))
		if saved, account, err = localAccount(ctx, env, url); err != nil {
			return saved, account, err
		}
	} else if err != nil {
		return saved, account, err
	}
	return saved, account, os.Remove(marker)
}

// localAccount is the saved sign-in that works at url.
func localAccount(ctx context.Context, env Env, url string) (config.Server, api.Account, error) {
	c, err := config.Load(env.Getenv)
	if err != nil {
		return config.Server{}, nil, err
	}
	for _, s := range c.Servers {
		if s.URL != url {
			continue
		}
		account := dial(s, session(env))
		if _, err := account.Me(ctx); api.CodeOf(err) == api.CodeUnauthorized {
			continue
		} else if err != nil {
			return s, nil, err
		}
		return s, account, nil
	}
	return config.Server{}, nil, notSignedIn{url}
}

// start runs bonito serve in the background and waits until it answers.
func start(ctx context.Context, env Env, dir string, options ...string) (runInfo, error) {
	return startWithPID(ctx, env, dir, nil, options...)
}

func startWithPID(ctx context.Context, env Env, dir string, childPID *int, options ...string) (runInfo, error) {
	var none runInfo
	c, err := config.Load(env.Getenv)
	if err != nil {
		return none, err
	}
	exe, err := os.Executable()
	if err != nil {
		return none, err
	}
	path := filepath.Join(dir, logFile)
	if info, err := os.Stat(path); err == nil && info.Size() > maxLog {
		if err := os.Truncate(path, 0); err != nil {
			return none, err
		}
	}
	log, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return none, err
	}
	defer log.Close()
	info, err := log.Stat()
	if err != nil {
		return none, err
	}

	args := []string{"serve", "--data", dir}
	for i := 0; i < len(options); i += 2 {
		if options[i+1] != "" {
			if options[i] == "--remember-relay" {
				args = append(args, options[i]+"="+options[i+1])
			} else {
				args = append(args, options[i], options[i+1])
			}
		}
	}
	cmd := exec.Command(exe, args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, log, log
	bucket, err := store.BucketOf(ctx, dir) // if it cannot be read, the server says what is wrong
	cmd.Env = append(childEnv(err != nil || bucket != "" && !store.KeysKept(dir)), "BONITO_HOME="+c.Dir())
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return none, fmt.Errorf("Cannot start the server: %w", err)
	}
	if childPID != nil {
		*childPID = cmd.Process.Pid
	}
	exited := make(chan struct{})
	go func() {
		cmd.Wait()
		close(exited)
	}()

	deadline := time.After(startWait)
	for {
		if run, ok := running(ctx, dir); ok {
			return run, nil
		}
		select {
		case <-exited:
			if run, ok := running(ctx, dir); ok {
				return run, nil
			}
			return none, startFailed(env, "The server stopped while starting.", path, info.Size())
		case <-deadline:
			cmd.Process.Kill()
			<-exited
			return none, startFailed(env, "The server did not answer in time, so it was stopped.", path, info.Size())
		case <-ctx.Done():
			cmd.Process.Kill()
			<-exited
			return none, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// startFailed shows what the server wrote since from and says why up gave up.
func startFailed(env Env, reason, path string, from int64) error {
	var tail []byte
	if f, err := os.Open(path); err == nil {
		defer f.Close()
		if info, err := f.Stat(); err == nil {
			from = max(from, info.Size()-4096)
		}
		if _, err := f.Seek(from, io.SeekStart); err == nil {
			tail, _ = io.ReadAll(f)
		}
	}
	lines := strings.Split(string(bytes.TrimSpace(tail)), "\n")
	for _, line := range lines[max(0, len(lines)-8):] {
		fmt.Fprintln(env.Stderr, "  "+clean(line))
	}
	return fmt.Errorf("%s The lines above are the end of %s.", reason, path)
}
