package cli

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/mount"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

const (
	mountProcess = "mount-process"
	mountsFolder = "mounts"
	mountFile    = "mount.json"
	flushWait    = 30 * time.Second // to send what is left when someone unmounts
	quitWait     = 5 * time.Second  // and when the computer shuts down
	stopWait     = 60 * time.Second
	ejectWait    = 3 * time.Second
)

func init() {
	register(Command{Name: mountProcess, Summary: "Serve one mount", Hidden: true, Run: mountInBackground})
}

// mountRecord is mount.json. It says what a private folder of a mount is for,
// and how to reach the process while one runs.
type mountRecord struct {
	Server      string `json:"server"`
	URL         string `json:"url"`
	MountOrigin string `json:"mount_origin,omitempty"`
	// Preserve an older name-based directory when resaving under an alias.
	KeyAlias string `json:"key_alias,omitempty"`
	Drive    string `json:"drive"`
	DriveID  string `json:"drive_id"`
	Prefix   string `json:"prefix,omitempty"`
	As       string `json:"as,omitempty"`      // the agent whose access it uses, instead of the person's
	Scope    string `json:"scope,omitempty"`   // the folder that agent was connected to
	Token    string `json:"token,omitempty"`   // the sum of a token from the environment
	Session  string `json:"session,omitempty"` // of the agent that asked for it
	Folder   string `json:"folder"`
	Cache    int64  `json:"cache,omitempty"`
	PID      int    `json:"pid,omitempty"`
	Address  string `json:"address,omitempty"`
	Key      string `json:"key,omitempty"`

	AppendLogs []string `json:"append_logs,omitempty"`

	// Instance is new with every start, and is no secret.
	Instance string `json:"instance,omitempty"`

	state string // the private folder
}

// mountState is what a running mount says about itself.
type mountState struct {
	Folder string     `json:"folder"`
	Server string     `json:"server"`
	Drive  string     `json:"drive"`
	As     string     `json:"as,omitempty"`
	Status vfs.Status `json:"status"`

	Steering   *steeringNote `json:"steering,omitempty"`
	AppendLogs []string      `json:"append_logs,omitempty"`

	// Instance is set only in the answer to the command that started the mount.
	Instance string `json:"mount_instance,omitempty"`
}

type spawned struct {
	mountRecord
	State string `json:"state"`
}

type spawnReply struct {
	State mountState `json:"state"`
	Error string     `json:"error,omitempty"`
	Busy  bool       `json:"busy,omitempty"` // another process shows the drive
}

type stopRequest struct {
	Force bool `json:"force"`
}

type stopReply struct {
	Unsent []string `json:"unsent,omitempty"`
	Cut    []string `json:"cut,omitempty"` // those that are not whole on this computer
	Left   int      `json:"left"`
	Error  string   `json:"error,omitempty"`
}

var plainID = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// who is empty for a mount with the person's own sign-in. Others do not share
// its files and its unsent work, nor each other's.
func (r mountRecord) who() string {
	if r.Token != "" {
		return "token " + r.Token
	}
	return r.As
}

// command is what a person types to get the folder back.
func (r mountRecord) command() string {
	cmd := "bonito mount"
	for _, p := range r.AppendLogs {
		cmd += " --append-log " + quote(p)
	}
	switch {
	case r.As != "":
		return cmd + " --as " + quote(r.As) + " " + quote(r.Drive)
	case r.Token != "":
		return cmd + " " + quote(r.Drive) + " with the same BONITO_TOKEN"
	}
	return cmd + " " + quote(r.Drive)
}

func asWords(as string) string {
	if as == "" {
		return ""
	}
	return " as " + clean(as)
}

func (r mountRecord) matchesServer(s config.Server) bool {
	address := strings.TrimRight(r.URL, "/")
	return address != "" && (address == strings.TrimRight(s.URL, "/") ||
		s.MountOrigin != "" && s.MountOrigin == cmp.Or(r.MountOrigin, address))
}

// Server names are local aliases and can be reassigned to another server.
func (r mountRecord) stateKey() string {
	return r.keyFor(cmp.Or(r.MountOrigin, strings.TrimRight(r.URL, "/")))
}

func (r mountRecord) keyFor(server string) string {
	sum := sha256.Sum256([]byte(server + "\x00" + r.DriveID + "\x00" + r.Prefix + "\x00" + r.who()))
	return "s-" + hex.EncodeToString(sum[:12])
}

func (r mountRecord) validStateKey() bool {
	key := filepath.Base(r.state)
	return key == r.stateKey() || key == mountKey(r.DriveID, r.Prefix, r.who()) ||
		key == r.keyFor(cmp.Or(r.KeyAlias, r.Server, r.URL))
}

// mountKey is the original directory name, before mounts were separated by server.
func mountKey(id, prefix, who string) string {
	if !plainID.MatchString(id) || prefix != "" || who != "" {
		text := id + "\x00" + prefix
		if who != "" {
			text += "\x00" + who
		}
		sum := sha256.Sum256([]byte(text))
		return hex.EncodeToString(sum[:12])
	}
	return id
}

// mountRecords reads what is known about the mounts of the person at this
// computer, and everyMount also about those of agents and tokens.
func mountRecords(config string) []mountRecord {
	return slices.DeleteFunc(everyMount(config), func(r mountRecord) bool { return r.who() != "" })
}

func everyMount(config string) []mountRecord {
	mounts, _ := scanMounts(config)
	return mounts
}

// A new mount can have a directory before it has a record. A record that
// exists but cannot be read makes the list incomplete.
func scanMounts(config string) (out []mountRecord, incomplete bool) {
	list, err := os.ReadDir(filepath.Join(config, mountsFolder))
	incomplete = err != nil && !errors.Is(err, fs.ErrNotExist)
	for _, e := range list {
		dir := filepath.Join(config, mountsFolder, e.Name())
		if r, err := readMount(dir); err == nil {
			out = append(out, r)
		} else if e.IsDir() && !errors.Is(err, fs.ErrNotExist) {
			incomplete = true
		}
	}
	return out, incomplete
}

func readMount(state string) (mountRecord, error) {
	r := mountRecord{state: state}
	data, err := os.ReadFile(filepath.Join(state, mountFile))
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(data, &r)
}

func (r mountRecord) save() error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(r.state, mountFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(data, '\n'))
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(r.state, mountFile))
}

// ask sends a request to the process of a mount.
func (r mountRecord) ask(ctx context.Context, path string, body, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+r.Address+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.Key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the mount answered %s", resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
}

// live asks the process of a mount how it is. The record may be left over, and
// the port taken by something else since, but that does not know the key.
func (r mountRecord) live(ctx context.Context) (mountState, bool) {
	var s mountState
	if r.Address == "" {
		return s, false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := r.ask(ctx, "/status", nil, &s)
	return s, err == nil && s.Folder != ""
}

func mountInBackground(ctx context.Context, env Env, _ []string) error {
	var plan spawned
	if err := json.NewDecoder(env.Stdin).Decode(&plan); err != nil {
		return errors.New("This command is for bonito itself. Use bonito mount.")
	}
	r := plan.mountRecord
	r.state = plan.State
	var once sync.Once
	reply := func(out spawnReply) {
		once.Do(func() {
			json.NewEncoder(env.Stdout).Encode(out)
			if f, ok := env.Stdout.(*os.File); ok {
				f.Close()
			}
		})
	}
	err := runMount(ctx, env, r, func(s mountState) { reply(spawnReply{State: s}) })
	if err != nil {
		reply(spawnReply{Error: clean(message(err)), Busy: errors.Is(err, mount.ErrMounted)})
	}
	return err
}

// connectMount opens the drive of a mount with the sign-in that is saved now.
func connectMount(env Env, r mountRecord) func(context.Context) (api.Drive, error) {
	return func(ctx context.Context) (api.Drive, error) {
		c, err := config.Load(env.Getenv)
		if err != nil {
			return nil, api.Errorf(api.CodeUnavailable, "%s", err)
		}
		if r.who() != "" {
			s, err := r.access(env, c)
			if err != nil {
				return nil, err
			}
			if r.URL != "" && !r.matchesServer(s) {
				return nil, api.Errorf(api.CodeUnauthorized, "This mount belongs to a different server. Check the server address before reconnecting.")
			}
			// The journal supplies the session on each commit. A connection default
			// would claim older saves whose session is unknown.
			return client.New(client.Config{URL: s.URL, Token: s.Token, Fingerprint: s.Fingerprint, Patience: -1, Moved: savedMove(env.Getenv, s)}).Open(ctx, r.DriveID)
		}
		s, _, err := c.Pick(r.Server + "/" + r.DriveID)
		if err != nil || !r.matchesServer(s) {
			i := slices.IndexFunc(c.Servers, r.matchesServer)
			if i < 0 {
				return nil, api.Errorf(api.CodeUnauthorized, "This computer is signed out of %s. Run bonito login %s.", cmp.Or(r.Server, r.URL), r.URL)
			}
			s = c.Servers[i]
		}
		return client.New(client.Config{URL: s.URL, Token: s.Token, Fingerprint: s.Fingerprint, Patience: -1, Moved: savedMove(env.Getenv, s)}).Open(ctx, r.DriveID)
	}
}

// access is the sign-in of a mount that does not use the person's.
func (r mountRecord) access(env Env, c *config.Config) (config.Server, error) {
	var none config.Server
	if r.Token != "" {
		if tokenSum(env.Getenv("BONITO_TOKEN")) != r.Token {
			return none, api.Errorf(api.CodeUnauthorized, "This folder was mounted with a token in BONITO_TOKEN. Set BONITO_URL and BONITO_TOKEN again and run bonito mount.")
		}
		s, _, err := c.Pick("")
		return s, err
	}
	a, err := agentSignIn(c, r.As)
	if err != nil {
		return none, api.Errorf(api.CodeUnauthorized, "%s", err)
	}
	if a.Folder != r.Scope || a.Server.Drive != "" && a.Server.Drive != r.DriveID {
		return none, api.Errorf(api.CodeUnauthorized, "%s is connected to something else now. Run bonito unmount %s, then bonito mount --as %s.", r.As, quote(r.Folder), r.As)
	}
	return a.current(c), nil
}

func agentSignIn(c *config.Config, agent string) (agentAccess, error) {
	a, err := loadAccess(c, agent)
	if errors.Is(err, fs.ErrNotExist) || err == nil && a.Server.Token == "" {
		return a, fmt.Errorf("%s is not connected. Run bonito connect %s first.", clean(agent), clean(agent))
	}
	return a, err
}

// folderSession names the saves of one mount. Mounts that start in the same
// second must not share it, or undoing one takes the other along.
func folderSession(now time.Time) string {
	return "folder-" + now.Format("20060102-150405") + "-" + strings.ToLower(rand.Text()[:4])
}

// beforeAttach runs under the journal lock. Even on the very first mount,
// status must be able to find a session interrupted before the control port
// was published. Never replace an older record on a failed attempt.
func (r mountRecord) beforeAttach() (func() error, error) {
	path := filepath.Join(r.state, mountFile)
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	r.PID, r.Address, r.Key, r.Instance, r.Session = 0, "", "", "", ""
	if err := r.save(); err != nil {
		return nil, err
	}
	return func() error { return os.Remove(path) }, nil
}

// runMount shows the drive until ctx ends, someone unmounts it, or bonito
// unmount asks for it.
func runMount(ctx context.Context, env Env, r mountRecord, ready func(mountState)) error {
	if err := os.MkdirAll(r.state, 0o700); err != nil {
		return err
	}
	if r.who() != "" && r.Session == "" {
		r.Session = folderSession(time.Now())
	}
	logger := log.New(env.Stderr, "", log.LstdFlags)
	watching, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	steering := watchSteering(watching, steeringPath(r.state))
	defer steering.close()
	connect := connectMount(env, r)
	m, err := mount.Start(ctx, mount.Options{
		Session: r.Session, AppendLogs: r.AppendLogs, BeforeAttach: r.beforeAttach,
		Connect: func(ctx context.Context) (api.Drive, error) {
			d, err := connect(ctx)
			if err != nil {
				steering.do(steering.settled)
				return nil, err
			}
			return watchedDrive{d, steering}, nil
		}, Dir: r.Folder, State: filepath.Join(r.state, "files"), Cache: r.cacheSize(env), Name: r.Drive, Browse: browse(env),
		Log: func(format string, args ...any) { logger.Print(clean(fmt.Sprintf(format, args...))) },
	})
	if err != nil {
		return err
	}

	r.Session = "" // the next run is another session
	state := func() mountState {
		return mountState{Folder: m.Dir(), Server: r.Server, Drive: r.Drive, As: r.As, Status: m.Status(), Steering: steering.note(), AppendLogs: r.AppendLogs}
	}
	// Whatever happens from here on, the folder goes away before the process does.
	quit := func(why error, wait time.Duration) error {
		detachNow(m)
		end, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		_, err := m.Close(end)
		r.Folder = m.Dir()
		r.PID, r.Address, r.Key, r.Instance = 0, "", "", ""
		return errors.Join(why, err, r.save())
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return quit(err, quitWait)
	}
	r.Folder, r.PID, r.Address, r.Key, r.Instance = m.Dir(), os.Getpid(), listener.Addr().String(), rand.Text(), rand.Text()
	instance := r.Instance // the record forgets it when the mount ends
	stopped := make(chan error, 1)
	var stopping atomic.Bool
	server := &http.Server{Handler: control(r.Key, state, func(req stopRequest) stopReply {
		end, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		stopping.Store(true)
		if err := m.Detach(end, req.Force); err != nil {
			stopping.Store(false)
			return stopReply{Error: err.Error()}
		}
		wait := flushWait
		if m.Status().State != vfs.Connected {
			wait = time.Second
		}
		end, cancel = context.WithTimeout(context.Background(), wait)
		defer cancel()
		left, err := m.Close(end)
		out := stopReply{Left: left}
		if left > 0 {
			out.Unsent, out.Cut = m.Left()
			out.Unsent = out.Unsent[:min(len(out.Unsent), len(out.Cut)+5)]
		}
		r.Folder, r.PID, r.Address, r.Key, r.Instance = m.Dir(), 0, "", "", ""
		stopped <- errors.Join(err, r.save())
		return out
	}), ReadHeaderTimeout: 5 * time.Second}
	go server.Serve(listener)
	if err := r.save(); err != nil {
		server.Close()
		return quit(err, quitWait)
	}
	steering.wait(steeringWait)
	started := state()
	started.Instance = instance
	ready(started)

	finish := func(err error) error {
		end, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		server.Shutdown(end) // the reply is still on its way
		return err
	}
	select {
	case err := <-stopped:
		return finish(err)
	case <-m.Gone():
		if stopping.Load() {
			return finish(<-stopped)
		}
		server.Close()
		err := quit(nil, flushWait)
		// Ejected by the person, unless the computer is going down with it.
		select {
		case <-ctx.Done():
		case <-time.After(ejectWait):
			unkeepMount(r.state)
		}
		return err
	case <-ctx.Done():
		if stopping.Load() {
			return finish(<-stopped)
		}
		server.Close()
		return quit(nil, quitWait)
	}
}

func detachNow(m *mount.Mount) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if m.Detach(ctx, false) == nil {
		return
	}
	ctx, cancel = context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	m.Detach(ctx, true)
}

// browse says whether the Finder shows the volume, and whether bonito open opens
// a browser. Tests turn it off.
func browse(env Env) bool { return env.Getenv("BONITO_NOBROWSE") == "" }

func control(key string, state func() mountState, stop func(stopRequest) stopReply) http.Handler {
	mux := http.NewServeMux()
	answer := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	var one sync.Mutex
	ended := false
	mux.HandleFunc("POST /status", func(w http.ResponseWriter, r *http.Request) { answer(w, state()) })
	mux.HandleFunc("POST /stop", func(w http.ResponseWriter, r *http.Request) {
		var req stopRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		one.Lock()
		defer one.Unlock()
		if ended {
			http.Error(w, "gone", http.StatusGone)
			return
		}
		out := stop(req)
		ended = out.Error == ""
		answer(w, out)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if subtle.ConstantTimeCompare([]byte(got), []byte(key)) != 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
