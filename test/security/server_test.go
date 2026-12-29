package security

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/cli"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/mcp"
	"github.com/bonito-labs/drive/internal/server"
)

// serverKnown are the real weaknesses of the store and server, recorded in the
// threat model. A check of sign-in routes is skipped where they are missing.
var serverKnown = map[string]string{}

const asCLI = "BONITO_ATTACK_CLI"

// TestMain lets the test binary be the bonito command, so that serve and the
// commands run as their own processes without a build.
func TestMain(m *testing.M) {
	if os.Getenv(asCLI) == "1" {
		if len(os.Args) > 1 && os.Args[1] == "serve" {
			// The server must not outlive a test binary that dies before its cleanup.
			go func() {
				io.Copy(io.Discard, os.Stdin)
				os.Exit(1)
			}()
		}
		// Go 1.26 patch releases differ: later ones cap the ranges of a request.
		// Lifting the cap makes ManyTinyRanges see the server's own behaviour.
		os.Setenv("GODEBUG", "httpservecontentmaxranges=0")
		os.Exit(cli.Main(context.Background(), os.Args[1:]))
	}
	os.Exit(m.Run())
}

var onlyServer sync.Once

// useServerKnown runs a test of the real server beside the others. Parallel
// tests start after the rest are done, so the table is never swapped under one.
func useServerKnown(t *testing.T) {
	t.Parallel()
	onlyServer.Do(func() { known = serverKnown })
}

// rig is a real server in this process, with one owner and one drive.
type rig struct {
	t        *testing.T
	ctx      context.Context
	dir      string
	srv      *server.Server
	web      *httptest.Server
	owner    api.NewToken
	ownerID  string
	drive    string
	problems []string
}

type skipCheck struct{ why string }

func newRig(t *testing.T, dir string) *rig {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	t.Cleanup(cancel)
	r := &rig{t: t, ctx: ctx, dir: dir}
	r.start()
	owner, err := r.srv.Store.Setup(ctx, "Olive", "Olive's laptop")
	r.must(err)
	r.owner = owner
	me, err := r.account(owner.Secret).Me(ctx)
	r.must(err)
	r.ownerID = me.User.ID
	info, err := r.account(owner.Secret).CreateDrive(ctx, "team")
	r.must(err)
	r.drive = info.ID
	return r
}

// start serves the data folder with the header timeout that serve sets.
func (r *rig) start() {
	srv, err := server.New(server.Config{Data: r.dir, Name: "attacked", MCP: mcp.Handler})
	// A process another test is starting holds a copy of a closed lock until it execs.
	for range 100 {
		if err == nil || !strings.Contains(err.Error(), "already using") {
			break
		}
		time.Sleep(20 * time.Millisecond)
		srv, err = server.New(server.Config{Data: r.dir, Name: "attacked", MCP: mcp.Handler})
	}
	r.must(err)
	web := httptest.NewUnstartedServer(srv)
	web.Config.ReadHeaderTimeout = 10 * time.Second
	web.Start()
	r.srv, r.web = srv, web
	r.t.Cleanup(func() {
		web.CloseClientConnections()
		srv.Close()
		web.Close()
	})
}

func (r *rig) must(err error) {
	if err != nil {
		panic(setupFailed{err.Error()})
	}
}

func (r *rig) failf(format string, args ...any) {
	r.problems = append(r.problems, fmt.Sprintf(format, args...))
}

func (r *rig) account(secret string) api.Account {
	return client.New(client.Config{URL: r.web.URL, Token: secret, Patience: -1})
}

func (r *rig) openIn(secret, drive string) api.Drive {
	d, err := r.account(secret).Open(r.ctx, drive)
	r.must(err)
	return d
}

func (r *rig) open(secret string) api.Drive { return r.openIn(secret, r.drive) }

func (r *rig) person(name string, role api.Role) (api.NewToken, string) {
	u, err := r.srv.Store.AddUser(r.ctx, api.User{Name: name})
	r.must(err)
	r.must(r.account(r.owner.Secret).SetMember(r.ctx, r.drive, u.ID, role))
	token, err := r.srv.Store.Issue(r.ctx, u.ID, api.TokenRequest{Label: name + "'s computer", Kind: api.DeviceToken})
	r.must(err)
	return token, u.ID
}

func (r *rig) token(by string, kind api.TokenKind, grants ...api.Grant) api.NewToken {
	made, err := r.account(by).CreateToken(r.ctx, api.TokenRequest{Label: "attack " + string(kind), Kind: kind, Grants: grants})
	r.must(err)
	return made
}

func (r *rig) commit(d api.Drive, ops ...api.Op) (api.CommitResult, error) {
	return d.Commit(r.ctx, api.CommitRequest{Key: api.NewKey(), Ops: ops})
}

func (r *rig) write(d api.Drive, p, s string) api.Entry {
	base := int64(0)
	if e, err := d.Stat(r.ctx, p); err == nil {
		base = e.Rev
	}
	result, err := r.commit(d, put(p, s, base))
	r.must(err)
	return result.Results[0].Entry
}

// send makes one request and returns the status and body.
func (r *rig) send(method, path, token, body string) (int, string) {
	req, err := http.NewRequestWithContext(r.ctx, method, r.web.URL+path, strings.NewReader(body))
	r.must(err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	r.must(err)
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(data)
}

type serverCheck struct {
	name string
	run  func(*rig)
}

func attackServer(t *testing.T, checks []serverCheck) {
	useServerKnown(t)
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var r *rig
			defer func() {
				switch p := recover().(type) {
				case nil:
					verdict(t, c.name, r.problems)
				case skipCheck:
					t.Skip(p.why)
				case setupFailed:
					t.Error("setup: " + p.err)
				default:
					panic(p)
				}
			}()
			r = newRig(t, t.TempDir())
			c.run(r)
		})
	}
}

// drives gives every attack of Drive its own drive on one server. Block uploads,
// commit keys and ids are all per drive.
func drives(t *testing.T, connect func(r *rig, secret, session string) api.Account) func(*testing.T) apitest.Open {
	r := newRig(t, t.TempDir())
	var mu sync.Mutex
	users := map[string]bool{}
	var made atomic.Int32
	return func(t *testing.T) apitest.Open {
		boss := connect(r, r.owner.Secret, "")
		info, err := boss.CreateDrive(t.Context(), fmt.Sprintf("d%d", made.Add(1)))
		if err != nil {
			t.Fatal(err)
		}
		return func(t *testing.T, g apitest.Grant) api.Drive {
			ctx := t.Context()
			mu.Lock()
			var added error
			if !users[g.Actor.User] {
				_, added = r.srv.Store.AddUser(ctx, api.User{ID: g.Actor.User, Name: g.Actor.Name})
				users[g.Actor.User] = added == nil
			}
			mu.Unlock()
			r.must(added)
			r.must(boss.SetMember(ctx, info.ID, g.Actor.User, api.Editor))
			req := api.TokenRequest{Label: g.Actor.Label, Kind: api.DeviceToken}
			if g.Prefix != "" || g.ReadOnly {
				req.Kind = api.AgentToken
				req.Grants = []api.Grant{{Drive: info.ID, Folder: g.Prefix, Write: !g.ReadOnly}}
			}
			if g.Prefix != "" {
				// A grant names a folder that exists.
				d, err := boss.Open(ctx, info.ID)
				r.must(err)
				if _, err := d.Stat(ctx, g.Prefix); err != nil {
					_, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: g.Prefix}}})
					if code := api.CodeOf(err); code == api.CodeExists || code == api.CodeBadName {
						panic(unreachable{}) // no such folder can be made, so no such grant either
					}
					r.must(err)
				}
			}
			token, err := r.srv.Store.Issue(ctx, g.Actor.User, req)
			r.must(err)
			d, err := connect(r, token.Secret, g.Actor.Session).Open(ctx, info.ID)
			r.must(err)
			return d
		}
	}
}

// driveTogether is Drive with the checks side by side. Each has its own drive,
// and writers that arrive together share one fsync.
func driveTogether(t *testing.T, fresh func(*testing.T) apitest.Open) {
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			verdict(t, c.name, execute(t, fresh, c))
		})
	}
}

func TestServerDriveInProcess(t *testing.T) {
	useServerKnown(t)
	driveTogether(t, drives(t, func(r *rig, secret, session string) api.Account {
		a, err := r.srv.Store.Account(secret, session)
		r.must(err)
		return a
	}))
}

func TestServerDriveOverHTTP(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: TestServerDriveInProcess attacks the same store")
	}
	useServerKnown(t)
	driveTogether(t, drives(t, func(r *rig, secret, session string) api.Account {
		return client.New(client.Config{URL: r.web.URL, Token: secret, Session: session, Patience: -1})
	}))
}

// served is bonito serve running as its own process on a throwaway home.
type served struct {
	cmd   *exec.Cmd
	home  string
	url   string
	token string
	drive string
	data  string
	logs  logBook
}

// command inherits nothing that could name a saved server or token of this computer.
func command(home string, args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = []string{asCLI + "=1", "HOME=" + home, "BONITO_HOME=" + filepath.Join(home, "bonito"), "PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.TempDir()}
	return cmd
}

func serveProcess(t *testing.T) *served {
	t.Helper()
	s := &served{home: t.TempDir()}
	s.data = filepath.Join(s.home, "data")
	s.cmd = command(s.home, "serve", "--listen", "127.0.0.1:0", "--data", s.data)
	out, err := s.cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready, drained := make(chan string, 1), make(chan struct{})
	go func() {
		defer close(drained)
		defer close(ready)
		lines := bufio.NewScanner(out)
		for lines.Scan() {
			s.logs.add(lines.Text())
			if _, url, ok := strings.Cut(lines.Text(), " at http://"); ok && strings.HasPrefix(lines.Text(), "Serving ") {
				ready <- "http://" + url
			}
		}
	}()
	t.Cleanup(func() {
		s.cmd.Process.Kill()
		<-drained
		s.cmd.Wait()
	})
	select {
	case s.url = <-ready:
	case <-time.After(10 * time.Second):
	}
	if s.url == "" {
		t.Fatalf("serve did not start: %s", s.logs.read())
	}
	saved, err := config.Load(func(name string) string {
		if name == "BONITO_HOME" {
			return filepath.Join(s.home, "bonito")
		}
		return ""
	})
	if err != nil || len(saved.Servers) != 1 {
		t.Fatalf("serve saved no sign-in: %v", err)
	}
	s.token = saved.Servers[0].Token
	drives, err := s.account(s.token).Drives(t.Context())
	if err != nil || len(drives) != 1 {
		t.Fatal(drives, err)
	}
	s.drive = drives[0].ID
	return s
}

func (s *served) account(token string) api.Account {
	return client.New(client.Config{URL: s.url, Token: token, Patience: -1})
}

func (s *served) cli(args ...string) string {
	out, _ := command(s.home, args...).CombinedOutput()
	return string(out)
}

// TestServerHTTP attacks bonito serve itself.
func TestServerHTTP(t *testing.T) {
	useServerKnown(t)
	s := serveProcess(t)
	revoke, answer := revokeWait, replyWait
	revokeWait, replyWait = 600*time.Millisecond, 2*time.Second
	t.Cleanup(func() { revokeWait, replyWait = revoke, answer })
	HTTP(t, Server{BaseURL: s.url, OwnerToken: s.token, Drive: s.drive, Logs: s.logs.read})
}
