package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/bonito-labs/drive/internal/config"
)

// autostart is start.json: what the job of this BONITO_HOME brings back at login.
type autostart struct {
	Start   *bool  `json:"at_login,omitempty"` // nil until the person has answered
	Server  string `json:"server,omitempty"`   // data folder of the server up ran last
	Program string `json:"program,omitempty"`  // the program the job runs
	Down    bool   `json:"down,omitempty"`     // bonito down, until up or the next login
	Today   bool   `json:"today,omitempty"`    // the job is new and this login is the one of the down
}

func (s autostart) on() bool { return s.Start != nil && *s.Start }

const (
	autostartFile = "start.json"
	keepFile      = "keep" // in a mount's private folder: mounted by the person, not unmounted since
	atLoginName   = "start-at-login"
)

var errNoJobs = errors.New("Starting at login is not supported on Windows yet.")

// jobSpec is what the login job runs, the same for launchd and systemd.
type jobSpec struct {
	Name    string
	Program string
	Env     [][2]string
	Log     string
}

// starter installs the login job of this system.
type starter interface {
	file() string
	usable(context.Context) error
	install(context.Context, jobSpec) error
	remove(context.Context) error
	note(context.Context) string // what else the person should know
}

// runTool runs launchctl, systemctl and loginctl. Tests replace it.
var runTool = func(ctx context.Context, name string, args ...string) ([]byte, error) {
	return withoutKeys(exec.CommandContext(ctx, name, args...)).CombinedOutput()
}

// The names of the job. Tests replace them.
var (
	launchdName = "dev.bonito.drive"
	systemdName = "bonito-drive"
)

var newStarter = func(env Env) (starter, error) {
	suffix, err := homeSuffix(env)
	if err != nil {
		return nil, err
	}
	home := env.Getenv("HOME")
	if !filepath.IsAbs(home) {
		return nil, errors.New("Cannot start at login because HOME is not set.")
	}
	if runtime.GOOS != "windows" && os.Geteuid() == 0 {
		return nil, errors.New("Starting at login is for a person's own account. Run this without sudo.")
	}
	switch runtime.GOOS {
	case "darwin":
		name := launchdName
		if suffix != "" {
			name += "." + suffix
		}
		return &launchd{name: name, home: home, uid: os.Getuid()}, nil
	case "linux":
		name := systemdName
		if suffix != "" {
			name += "-" + suffix
		}
		base := env.Getenv("XDG_CONFIG_HOME")
		if !filepath.IsAbs(base) {
			base = filepath.Join(home, ".config")
		}
		return &systemd{name: name, folder: filepath.Join(base, "systemd", "user"), uid: os.Getuid()}, nil
	}
	return nil, errNoJobs
}

func configDir(env Env) (string, error) {
	c, err := config.Load(env.Getenv)
	if err != nil {
		return "", err
	}
	if c.Dir() == "" {
		return "", errors.New("Cannot find the config folder. Set BONITO_HOME to a folder.")
	}
	return filepath.Abs(c.Dir())
}

// homeSuffix tells apart the jobs of two BONITO_HOMEs. The usual one has none.
func homeSuffix(env Env) (string, error) {
	dir, err := configDir(env)
	if err != nil {
		return "", err
	}
	usual, err := configDir(Env{Getenv: func(name string) string {
		if name == "BONITO_HOME" {
			return ""
		}
		return env.Getenv(name)
	}})
	if err == nil && usual == dir {
		return "", nil
	}
	sum := sha256.Sum256([]byte(dir))
	return hex.EncodeToString(sum[:4]), nil
}

func readAutostart(dir string) autostart {
	var s autostart
	if data, err := os.ReadFile(filepath.Join(dir, autostartFile)); err == nil {
		_ = json.Unmarshal(data, &s)
	}
	return s
}

func changeAutostart(dir string, change func(*autostart)) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lock, err := waitLock(filepath.Join(dir, "start.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	s := readAutostart(dir)
	before, _ := json.Marshal(s)
	change(&s)
	after, err := json.Marshal(s)
	if err != nil || string(after) == string(before) {
		return err
	}
	return writeFileWhole(filepath.Join(dir, autostartFile), after, 0o600)
}

func writeFileWhole(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Chmod(mode), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func keepMount(state string) { _ = os.WriteFile(filepath.Join(state, keepFile), nil, 0o600) }

func unkeepMount(state string) { _ = os.Remove(filepath.Join(state, keepFile)) }

func keptMount(state string) bool {
	_, err := os.Stat(filepath.Join(state, keepFile))
	return err == nil
}

// programPath is the path the person runs, which an update leaves in place.
func programPath() (string, error) {
	exe, err := executable()
	if err != nil {
		return "", err
	}
	path := exe
	typed := os.Args[0]
	if !strings.ContainsRune(typed, filepath.Separator) {
		typed, err = exec.LookPath(typed)
	} else {
		typed, err = filepath.Abs(typed)
	}
	if err == nil && sameProgram(typed, exe) {
		path = typed
	}
	// Homebrew keeps each version in its own folder and links the current one.
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		if prefix, _, ok := strings.Cut(filepath.ToSlash(resolved), "/Cellar/"); ok {
			if stable := filepath.Join(prefix, "bin", filepath.Base(resolved)); sameProgram(stable, exe) {
				path = stable
			}
		}
	}
	if strings.Contains(path, "/AppTranslocation/") {
		return "", errors.New("This program runs from a temporary folder of macOS. Move it to a folder of your own, then try again.")
	}
	return path, nil
}

func sameProgram(a, b string) bool {
	x, err := os.Stat(a)
	if err != nil {
		return false
	}
	y, err := os.Stat(b)
	return err == nil && os.SameFile(x, y)
}

func loginJob(env Env, dir string, s autostart) jobSpec {
	log := filepath.Join(dir, "login.log")
	if s.Server != "" {
		log = filepath.Join(s.Server, logFile)
	}
	j := jobSpec{Program: s.Program, Log: log, Env: [][2]string{{"HOME", env.Getenv("HOME")}, {"BONITO_HOME", dir}}}
	if v := env.Getenv("BONITO_NOBROWSE"); v != "" {
		j.Env = append(j.Env, [2]string{"BONITO_NOBROWSE", v})
	}
	return j
}

// ensureJob writes the job again when something changed. repair takes the
// program that runs now; without it the job's program changes only once it is
// gone, so that a second copy of bonito does not take the job over.
func ensureJob(ctx context.Context, env Env, repair bool) error {
	dir, err := configDir(env)
	if err != nil {
		return err
	}
	jobs, err := newStarter(env)
	if err != nil {
		return err
	}
	program := readAutostart(dir).Program
	if _, err := os.Stat(program); repair || err != nil {
		if program, err = programPath(); err != nil {
			return err
		}
	}
	if err := changeAutostart(dir, func(s *autostart) { s.Program = program }); err != nil {
		return err
	}
	return jobs.install(ctx, loginJob(env, dir, readAutostart(dir)))
}

func enableLogin(ctx context.Context, env Env) error {
	dir, err := configDir(env)
	if err != nil {
		return err
	}
	jobs, err := newStarter(env)
	if err != nil {
		return err
	}
	if err := jobs.usable(ctx); err != nil {
		return err
	}
	// Mounts made before there was a job count too.
	for _, r := range mountRecords(dir) {
		if _, ok := r.live(ctx); ok {
			keepMount(r.state)
		}
	}
	before := readAutostart(dir).Start
	_, noJob := os.Stat(jobs.file())
	yes := true
	// A job installed now must not undo a bonito down of this login.
	if err := changeAutostart(dir, func(s *autostart) { s.Start, s.Today = &yes, noJob != nil && s.Down }); err != nil {
		return err
	}
	if err := ensureJob(ctx, env, true); err != nil {
		return errors.Join(err, changeAutostart(dir, func(s *autostart) { s.Start = before }))
	}
	return nil
}

func disableLogin(ctx context.Context, env Env) error {
	dir, err := configDir(env)
	if err != nil {
		return err
	}
	no := false
	if err := changeAutostart(dir, func(s *autostart) { s.Start = &no }); err != nil {
		return err
	}
	jobs, err := newStarter(env)
	if errors.Is(err, errNoJobs) {
		return nil
	}
	if err != nil {
		return err
	}
	return jobs.remove(ctx)
}

// loginFlags are --login and --no-login.
type loginFlags struct{ on, off *bool }

func addLoginFlags(fs *flag.FlagSet) loginFlags {
	return loginFlags{
		fs.Bool("login", false, "start this again when you log in"),
		fs.Bool("no-login", false, "do not start it when you log in"),
	}
}

// unsetLoginFlags is for a command that has no such options.
func unsetLoginFlags() loginFlags { return loginFlags{new(bool), new(bool)} }

func (f loginFlags) check() error {
	if *f.on && *f.off {
		return Usagef("use --login or --no-login, not both.")
	}
	return nil
}

// apply does what was asked for, and otherwise looks after a job that is there.
func (f loginFlags) apply(ctx context.Context, env Env, asJSON bool) error {
	dir, err := configDir(env)
	if err != nil {
		return err
	}
	switch {
	case *f.on:
		if err := enableLogin(ctx, env); err != nil {
			return err
		}
		if !asJSON {
			sayLoginOn(ctx, env)
		}
	case *f.off:
		if err := disableLogin(ctx, env); err != nil {
			return err
		}
		if !asJSON {
			fmt.Fprintln(env.Stdout, "Bonito will not start when you log in.")
		}
	case readAutostart(dir).on():
		if err := ensureJob(ctx, env, !asJSON && isTerminal(env.Stdin)); err != nil {
			fmt.Fprintf(env.Stderr, "Bonito may not start at your next login: %s\n", clean(message(err)))
		}
	}
	return nil
}

func sayLoginOn(ctx context.Context, env Env) {
	fmt.Fprintln(env.Stdout, "Bonito starts when you log in.")
	if jobs, err := newStarter(env); err == nil {
		if note := jobs.note(ctx); note != "" {
			fmt.Fprintln(env.Stdout, note)
		}
	}
}

// offerLogin asks once, and only a person at a terminal.
func offerLogin(ctx context.Context, env Env, f loginFlags, asJSON bool) {
	if *f.on || *f.off || asJSON || !isTerminal(env.Stdin) || managed() {
		return
	}
	dir, err := configDir(env)
	if err != nil || readAutostart(dir).Start != nil {
		return
	}
	jobs, err := newStarter(env)
	if err != nil || jobs.usable(ctx) != nil {
		return
	}
	fmt.Fprint(env.Stderr, "\nStart Bonito when you log in? [Y/n] ")
	answered := make(chan string, 1)
	go func() {
		line, err := readLine(env.Stdin)
		if err != nil && line == "" {
			close(answered)
			return
		}
		answered <- strings.ToLower(strings.TrimSpace(line))
	}()
	var answer string
	select {
	case <-ctx.Done():
		fmt.Fprintln(env.Stderr)
		return
	case a, ok := <-answered:
		if !ok {
			fmt.Fprintln(env.Stderr)
			return
		}
		answer = a
	}
	switch answer {
	case "", "y", "yes":
		if err := enableLogin(ctx, env); err != nil {
			fmt.Fprintf(env.Stderr, "That did not work: %s\n", clean(message(err)))
			return
		}
		sayLoginOn(ctx, env)
	case "n", "no":
		no := false
		if err := changeAutostart(dir, func(s *autostart) { s.Start = &no }); err == nil {
			fmt.Fprintln(env.Stderr, "All right. To change it: bonito "+loginCommand(dir)+" --login")
		}
	}
}

// readLine reads up to a newline and no further.
func readLine(r io.Reader) (string, error) {
	var line []byte
	one := make([]byte, 1)
	for len(line) < 100 {
		n, err := r.Read(one)
		if n == 1 {
			if one[0] == '\n' {
				return string(line) + "\n", nil
			}
			line = append(line, one[0])
		}
		if err != nil {
			return string(line), err
		}
	}
	return string(line), nil
}

// hasServer says whether this computer keeps a server, or else only mounts.
func hasServer(dir string) bool {
	if readAutostart(dir).Server != "" {
		return true
	}
	_, err := os.Stat(filepath.Join(dir, "server", runFile))
	return err == nil
}

func loginCommand(dir string) string {
	if hasServer(dir) {
		return "up"
	}
	return "mount"
}

// loginLine is the line of bonito status, empty where there is nothing to say.
func loginLine(env Env) (string, bool) {
	dir, err := configDir(env)
	if err != nil {
		return "", false
	}
	if managed() {
		return "At login: the service starts by itself when the computer starts.", true
	}
	s := readAutostart(dir)
	jobs, err := newStarter(env)
	if err != nil {
		return "", false
	}
	command := "bonito " + loginCommand(dir)
	if !s.on() {
		return fmt.Sprintf("At login: does not start. To change that: %s --login", command), false
	}
	_, noJob := os.Stat(jobs.file())
	_, noProgram := os.Stat(s.Program)
	if errors.Is(noJob, fs.ErrNotExist) || errors.Is(noProgram, fs.ErrNotExist) {
		return fmt.Sprintf("At login: set up, but not all of it is there. To repair it: %s --login", command), false
	}
	return "At login: Bonito starts by itself.", true
}
