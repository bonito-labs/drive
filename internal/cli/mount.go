package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/mount"
	"github.com/bonito-labs/drive/internal/names"
)

func init() {
	register(Command{Name: "mount", Summary: "Show a drive as a folder of this computer", Run: mountCommand})
}

const mountWait = 90 * time.Second // the first listing of a large drive takes a while

func mountCommand(ctx context.Context, env Env, args []string) error {
	fs := flags("mount")
	foreground := fs.Bool("foreground", false, "stay in this terminal until Ctrl-C")
	cache := fs.Int("cache", 0, "`GB` of file content to keep on this computer (default: 10)")
	as := fs.String("as", "", "mount as this connected `AGENT`, with what it may use and in its name")
	asJSON := fs.Bool("json", false, "print JSON")
	var logs []string
	fs.Func("append-log", "combine distinct, independent lines appended to this relative `PATH` (repeatable)", func(p string) error {
		name, err := names.Clean(p)
		if err != nil {
			return err
		}
		logs = append(logs, name)
		return nil
	})
	login := addLoginFlags(fs)
	const usage = "mount [options] [DRIVE] [FOLDER]"
	dropKeys()
	rest, ok, err := parse(env, fs, args, usage, -1)
	if !ok {
		if err == nil {
			fmt.Fprint(env.Stdout, "Every program can open and save the files in the folder. Without FOLDER it is the one\nof the last time, or ~/Bonito/DRIVE. bonito unmount takes it away again.\n")
		}
		return err
	}
	if len(rest) > 2 || slices.Contains(rest, "") || *cache < 0 || int64(*cache) > math.MaxInt64>>30 {
		return Usagef("type it as: bonito %s", usage)
	}
	if err := login.check(); err != nil {
		return err
	}
	// Turning it off needs no mount.
	if *login.off && len(rest) == 0 && len(logs) == 0 {
		return login.apply(ctx, env, *asJSON)
	}
	name, folder := "", ""
	switch {
	case len(rest) == 2:
		name, folder = rest[0], rest[1]
	case len(rest) == 1 && looksLikeFolder(rest[0]):
		folder = rest[0]
	case len(rest) == 1:
		name = rest[0]
	}
	// The shell of a connected agent gets no more than the agent.
	switch agent, _, _, err := connectedAgent(env); {
	case err != nil:
		return err
	case agent == "":
	case *as != "" && *as != agent:
		return api.Errorf(api.CodeForbidden, "%s is running this command and can mount only as itself.", agent)
	default:
		*as = agent
	}
	r, err := planMountAs(ctx, env, *as, name, folder)
	if err != nil {
		return err
	}
	slices.Sort(logs)
	r.AppendLogs = slices.Compact(logs)
	if live, ok := r.live(ctx); ok {
		if err := r.checkLogs(live); err != nil {
			return err
		}
		if folder != "" && !sameFolder(live.Folder, r.Folder) {
			return fmt.Errorf("%s is already shown in %s. Run bonito unmount %s first.", clean(r.Drive), clean(live.Folder), quote(live.Folder))
		}
		keepMount(r.state)
		if err := r.printMounted(env, live, true, *asJSON); err != nil {
			return err
		}
		return afterMount(ctx, env, login, *asJSON)
	}
	if err := mount.Allowed(r.Folder); err != nil {
		return err
	}
	if *cache > 0 {
		r.Cache = int64(*cache) << 30
	}
	if *foreground {
		return runMount(ctx, env, r, func(live mountState) {
			r.printMounted(env, live, false, *asJSON)
		})
	}
	live, err := spawnMount(ctx, env, r)
	if err != nil {
		return err
	}
	if err := r.printMounted(env, live, false, *asJSON); err != nil {
		return err
	}
	if !*asJSON {
		tellNotice(ctx, env, r.Server)
	}
	return afterMount(ctx, env, login, *asJSON)
}

func (r mountRecord) checkLogs(live mountState) error {
	if len(r.AppendLogs) != 0 && !slices.Equal(r.AppendLogs, live.AppendLogs) {
		return fmt.Errorf("To change the append logs, run bonito unmount %s first.", quote(live.Folder))
	}
	return nil
}

// afterMount looks after the login job, on a computer that only mounts also by
// asking for one.
func afterMount(ctx context.Context, env Env, login loginFlags, asJSON bool) error {
	if err := login.apply(ctx, env, asJSON); err != nil {
		return err
	}
	if dir, err := configDir(env); err == nil && !hasServer(dir) {
		offerLogin(ctx, env, login, asJSON)
	}
	return nil
}

func (r mountRecord) printMounted(env Env, live mountState, already, asJSON bool) error {
	if asJSON {
		return printJSON(env.Stdout, live)
	}
	word := "is"
	if already {
		word = "is already"
	}
	fmt.Fprintf(env.Stdout, "%s %s in %s%s\n", clean(live.Drive), word, clean(live.Folder), asWords(live.As))
	r.warnInterrupted(env.Stdout)
	if live.As != "" && live.Status.ReadOnly {
		fmt.Fprintf(env.Stdout, "%s can read there, not change files.\n", clean(live.As))
	}
	for _, path := range live.AppendLogs {
		fmt.Fprintf(env.Stdout, "Combining independent lines appended to %s. Give each record a unique ID.\n", clean(path))
	}
	if isDraft(live.Drive) {
		fmt.Fprintln(env.Stdout, draftWords)
	}
	if !already {
		fmt.Fprintln(env.Stdout, writerWords)
		live.Steering.tellMount(env, live.Drive, r)
	}
	return nil
}

// isDraft tells the name of a draft, team/my draft, from that of a drive.
func isDraft(name string) bool { return strings.Contains(name, "/") }

const writerWords = "Undo cannot separate writers who share this folder. For another agent: bonito connect AGENT, then bonito mount --as AGENT DRIVE FOLDER."

const draftWords = "This is a draft. What you change here reaches the drive when the draft is accepted."

// looksLikeFolder tells a folder from the name of a drive, which has no slash
// at the start and is not a folder here.
func looksLikeFolder(arg string) bool {
	return filepath.IsAbs(arg) || arg == "." || arg == ".." || arg == "~" ||
		strings.HasPrefix(arg, "."+string(filepath.Separator)) || strings.HasPrefix(arg, "..") || strings.HasPrefix(arg, "~/")
}

func quote(s string) string {
	s = clean(s)
	if strings.ContainsAny(s, " '\"$&()*;<>?[\\]`{|}~#!") {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	return s
}

func sameFolder(a, b string) bool {
	return a == b || resolved(a) == resolved(b)
}

// resolved follows links in the parents only: looking at the folder itself
// could ask a mount that does not answer.
func resolved(dir string) string {
	if to, err := os.Readlink(dir); err == nil {
		if !filepath.IsAbs(to) {
			to = filepath.Join(filepath.Dir(dir), to)
		}
		dir = to
	}
	if parent, err := filepath.EvalSymlinks(filepath.Dir(dir)); err == nil {
		return filepath.Join(parent, filepath.Base(dir))
	}
	return dir
}

// planMount finds the drive and the folder to show it in. A drive that was
// mounted here before is also found without its server.
func planMount(ctx context.Context, env Env, name, folder string) (mountRecord, error) {
	return planMountAs(ctx, env, "", name, folder)
}

func planMountAs(ctx context.Context, env Env, as, name, folder string) (mountRecord, error) {
	var none mountRecord
	c, err := config.Load(env.Getenv)
	if err != nil {
		return none, err
	}
	home := env.Getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if folder == "~" || strings.HasPrefix(folder, "~/") {
		folder = filepath.Join(home, folder[1:])
	}
	if folder != "" {
		if folder, err = filepath.Abs(folder); err != nil {
			return none, err
		}
		if err := mount.Allowed(folder); err != nil {
			return none, err
		}
	}
	var access agentAccess
	if as != "" {
		if access, err = agentSignIn(c, as); err != nil {
			return none, err
		}
		c.Use(access.current(c))
	}
	if c.Dir() == "" {
		return none, errors.New("Cannot find the config folder. Set BONITO_HOME to a folder.")
	}
	server, want, err := c.Pick(name)
	if err != nil {
		return none, err
	}
	known := everyMount(c.Dir())
	r := mountRecord{Server: server.Name, URL: server.URL, MountOrigin: server.MountOrigin, As: as, Scope: access.Folder}
	if token := env.Getenv("BONITO_TOKEN"); as == "" && token != "" {
		r.Token = tokenSum(token)
	}
	if r.As != "" || r.Token != "" {
		r.Session = session(env)
	}
	sameServer := func(k mountRecord) bool {
		return k.matchesServer(server) && k.validStateKey()
	}

	look, cancel := context.WithTimeout(ctx, 3*time.Second)
	_, info, err := chooseDrive(look, env, c, name)
	if look.Err() != nil && ctx.Err() == nil {
		err = api.Errorf(api.CodeUnavailable, "Cannot reach the server at %s. The first time, a drive needs its server to mount.", server.URL)
	}
	cancel()
	switch {
	case err == nil:
		r.Drive, r.DriveID, r.Prefix = info.Name, info.ID, info.Prefix
		if info.Draft != "" {
			r.Drive = want
		}
	case ctx.Err() != nil:
		return none, ctx.Err()
	case api.CodeOf(err) == api.CodeUnavailable:
		same := func(k mountRecord) bool {
			return k.who() == r.who() && sameServer(k) && (want == "" || k.Drive == want || k.DriveID == want)
		}
		i := slices.IndexFunc(known, same)
		if i >= 0 && want != "" && slices.ContainsFunc(known, func(k mountRecord) bool { return same(k) && k.DriveID != known[i].DriveID }) {
			return none, severalDrives(fmt.Sprintf("Several drives are called %s. Use the drive's id in place of the name.", clean(want)))
		}
		if i < 0 {
			return none, err
		}
		r.Drive, r.DriveID, r.Prefix = known[i].Drive, known[i].DriveID, known[i].Prefix
	default:
		return none, err
	}
	r.state = filepath.Join(c.Dir(), mountsFolder, r.stateKey())
	i := slices.IndexFunc(known, func(k mountRecord) bool {
		return k.state == r.state
	})
	if i >= 0 && !sameServer(known[i]) {
		return none, errors.New("The saved mount belongs to another server. Check the server address before mounting.")
	}
	if i < 0 {
		i = slices.IndexFunc(known, func(k mountRecord) bool {
			return sameServer(k) && k.DriveID == r.DriveID && k.Prefix == r.Prefix && k.who() == r.who()
		})
	}
	if i >= 0 {
		k := known[i]
		r.state = k.state
		if !r.validStateKey() {
			if filepath.Base(k.state) == k.stateKey() {
				r.MountOrigin = cmp.Or(k.MountOrigin, strings.TrimRight(k.URL, "/"))
			} else {
				r.KeyAlias = cmp.Or(k.KeyAlias, k.Server, k.URL)
			}
		}
		r.Folder, r.Cache, r.PID, r.Address, r.Key = k.Folder, k.Cache, k.PID, k.Address, k.Key
	}

	switch {
	case folder != "":
		r.Folder = folder
	case r.Folder == "":
		if home == "" {
			return none, Usagef("say where to show the drive: bonito mount %s FOLDER", quote(cmp.Or(name, r.Drive)))
		}
		base := strings.Map(func(c rune) rune {
			if strings.ContainsRune(`/\:`, c) || unsafeRune(c) {
				return '-'
			}
			return c
		}, r.Drive)
		if strings.Trim(base, ". ") == "" {
			base = "Drive"
		}
		if as != "" {
			base += " (" + as + ")"
		}
		r.Folder = filepath.Join(home, "Bonito", base)
		if slices.ContainsFunc(known, func(k mountRecord) bool { return k.state != r.state && sameFolder(k.Folder, r.Folder) }) {
			r.Folder += " (" + clean(cmp.Or(r.Server, r.DriveID)) + ")"
		}
	}
	for _, k := range known {
		if k.state != r.state && sameFolder(k.Folder, r.Folder) {
			if _, ok := k.live(ctx); ok {
				return none, fmt.Errorf("%s already shows %s. Choose another folder, or run bonito unmount %s first.", clean(k.Folder), clean(k.Drive), quote(k.Folder))
			}
		}
	}
	return r, nil
}

// spawnMount runs a mount in the background and waits until the folder is there.
func spawnMount(ctx context.Context, env Env, r mountRecord) (mountState, error) {
	var none mountState
	c, err := config.Load(env.Getenv)
	if err != nil {
		return none, err
	}
	exe, err := os.Executable()
	if err != nil {
		return none, err
	}
	if err := os.MkdirAll(r.state, 0o700); err != nil {
		return none, err
	}
	path := filepath.Join(r.state, "mount.log")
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
	plan, err := json.Marshal(spawned{r, r.state})
	if err != nil {
		return none, err
	}
	answer, tell, err := os.Pipe()
	if err != nil {
		return none, err
	}
	defer answer.Close()

	cmd := exec.Command(exe, mountProcess)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(string(plan)), tell, log
	cmd.Dir = r.state
	cmd.Env = append(childEnv(false), "BONITO_HOME="+c.Dir())
	detach(cmd)
	err = cmd.Start()
	tell.Close()
	if err != nil {
		return none, fmt.Errorf("Cannot start the mount: %w", err)
	}
	exited := make(chan struct{})
	go func() {
		cmd.Wait()
		close(exited)
	}()
	reply := make(chan spawnReply, 1)
	go func() {
		var got spawnReply
		if err := json.NewDecoder(io.LimitReader(answer, 1<<20)).Decode(&got); err != nil {
			got.Error = "The mount stopped while starting. See " + path + "."
		}
		reply <- got
	}()
	select {
	case got := <-reply:
		if got.Busy {
			<-exited
			return joinMount(ctx, c.Dir(), r)
		}
		if got.Error != "" {
			<-exited
			return none, errors.New(got.Error)
		}
		keepMount(r.state)
		return got.State, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-time.After(mountWait):
		err = fmt.Errorf("The drive did not show up in %s in time, so the mount was stopped. See %s.", clean(r.Folder), path)
	}
	// It takes its folder away before it ends.
	stopProcess(cmd.Process.Pid)
	select {
	case <-exited:
	case <-time.After(stopWait):
		cmd.Process.Kill()
		detachDead(r.state)
	}
	return none, err
}

// joinMount waits for a mount that another command is starting.
func joinMount(ctx context.Context, config string, r mountRecord) (mountState, error) {
	ctx, cancel := context.WithTimeout(ctx, mountWait)
	defer cancel()
	for ctx.Err() == nil {
		for _, k := range everyMount(config) {
			if k.state != r.state {
				continue
			}
			if s, ok := k.live(ctx); ok {
				return s, r.checkLogs(s)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	return mountState{}, fmt.Errorf("Another process already shows %s, but it does not answer. Run bonito unmount --force %s and try again.", clean(r.Drive), quote(r.Drive))
}

// detachDead removes a mount whose process is gone.
func detachDead(state string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return mount.Clear(ctx, filepath.Join(state, "files"))
}
