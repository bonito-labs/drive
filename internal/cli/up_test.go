package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/privatefile"
	"github.com/bonito-labs/drive/internal/store"
)

// up starts this test binary as "bonito serve", on free ports of 127.0.0.1.
func init() {
	if len(os.Args) > 1 && os.Args[1] == "serve" {
		localAddress, lanAddress = "127.0.0.1:0", "127.0.0.1:0"
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		os.Exit(Main(ctx, os.Args[1:]))
	}
}

// computer is one person's home folder.
type computer map[string]string

func newComputer(t *testing.T) computer {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BONITO_HOME", filepath.Join(home, "bonito"))
	for _, name := range []string{"BONITO_URL", "BONITO_TOKEN", "BONITO_DRIVE"} {
		t.Setenv(name, "")
	}
	c := computer{"HOME": home, "BONITO_HOME": filepath.Join(home, "bonito")}
	t.Cleanup(func() {
		dir := filepath.Join(c["BONITO_HOME"], "server")
		if run, ok := running(context.Background(), dir); ok {
			c.run("down")
			if processAlive(run.PID) {
				stopProcess(run.PID)
				t.Errorf("down left process %d running", run.PID)
			}
		}
	})
	return c
}

func (c computer) run(args ...string) result { return bonito(c, "", args...) }

func (c computer) ok(t *testing.T, args ...string) result {
	t.Helper()
	r := c.run(args...)
	if r.status != 0 {
		t.Fatalf("bonito %s: %+v", strings.Join(args, " "), r)
	}
	return r
}

func (c computer) config(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Load(func(k string) string { return c[k] })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func (c computer) saved(t *testing.T) config.Server {
	t.Helper()
	s, _, err := c.config(t).Pick("")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (c computer) me(t *testing.T) api.Me {
	t.Helper()
	me, err := client.New(clientConfig(c.saved(t))).Me(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return me
}

func (c computer) status(t *testing.T) statusReport {
	t.Helper()
	var report statusReport
	if err := json.Unmarshal([]byte(c.ok(t, "status", "--json").out), &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func (c computer) up(t *testing.T, args ...string) upResult {
	t.Helper()
	var made upResult
	if err := json.Unmarshal([]byte(c.ok(t, append([]string{"up", "--json"}, args...)...).out), &made); err != nil {
		t.Fatal(err)
	}
	return made
}

// linkIn takes the link out of the command that invite prints.
func linkIn(t *testing.T, out string) string {
	t.Helper()
	link, ok := strings.CutPrefix(strings.TrimSuffix(out, "'\n"), "bonito join '")
	if !ok || strings.ContainsAny(link, "\n'") {
		t.Fatalf("not one join command: %q", out)
	}
	return link
}

func TestUpAndDown(t *testing.T) {
	a := newComputer(t)
	var wg sync.WaitGroup
	results := make([]result, 2)
	for i := range results {
		wg.Go(func() { results[i] = a.run("up", "--json", "--name", "Studio") })
	}
	wg.Wait()
	var two [2]upResult
	for i, r := range results {
		if r.status != 0 || json.Unmarshal([]byte(r.out), &two[i]) != nil {
			t.Fatalf("up: %+v", r)
		}
	}
	if two[0].Started == two[1].Started || two[0].URL != two[1].URL || two[0].Drive != "Drive" || two[1].Drive != "Drive" {
		t.Fatalf("two at once: %+v", two)
	}
	dir := two[0].Data
	first, ok := running(context.Background(), dir)
	if !ok {
		t.Fatal("not running")
	}
	if err := privatefile.CheckFile(filepath.Join(dir, runFile)); err != nil {
		t.Fatal(err)
	}

	r := a.ok(t, "up")
	for _, want := range []string{"already running", "Drive: Drive", "bonito open", "bonito invite --me", "bonito connect"} {
		if !strings.Contains(r.out, want) {
			t.Errorf("up does not say %q: %s", want, r.out)
		}
	}
	report := a.status(t)
	if !report.Running || len(report.Servers) != 1 || len(report.Servers[0].Drives) != 1 || report.Sharing == nil || report.Sharing.Share {
		t.Fatalf("status: %+v", report)
	}

	a.ok(t, "down")
	if processAlive(first.PID) {
		t.Fatal("down left the server running")
	}
	if _, err := os.Stat(filepath.Join(dir, runFile)); !os.IsNotExist(err) {
		t.Fatalf("run.json is left: %v", err)
	}
	if a.status(t).Running {
		t.Fatal("status says it runs")
	}
	if r := a.ok(t, "down"); !strings.Contains(r.out, "No server is running") {
		t.Fatalf("down twice: %+v", r)
	}

	// The next start is on another port; the saved address must follow.
	again := a.up(t)
	if !again.Started || a.saved(t).URL != again.URL || len(a.config(t).Servers) != 1 {
		t.Fatalf("after down: %+v %+v", again, a.config(t).Servers)
	}
	if got := a.me(t).Server.Name; got != "Studio" {
		t.Fatalf("name is %q", got)
	}
}

func TestHealth(t *testing.T) {
	c := newComputer(t)
	up := c.up(t)
	address := strings.TrimPrefix(up.URL, "http://")
	if got := c.ok(t, "health", address); got.out != "ok\n" {
		t.Errorf("%q", got.out)
	}
	other := httptest.NewServer(http.NotFoundHandler())
	defer other.Close()
	if got := c.run("health", strings.TrimPrefix(other.URL, "http://")); got.status == 0 {
		t.Error("took something else for a Bonito server")
	}
	c.ok(t, "down")
	if got := c.run("health", address); got.status == 0 {
		t.Error("a stopped server is healthy")
	}
}

func TestUpWithStaleRunFile(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Bonito-Instance", "someone-else")
	}))
	defer other.Close()
	// Our own process id stands for one that now belongs to another program.
	for name, stale := range map[string]runInfo{
		"another program": {PID: os.Getpid(), URL: other.URL, Instance: "old"},
		"nobody":          {PID: 1 << 22, URL: "http://127.0.0.1:1", Instance: "old"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newComputer(t)
			dir := filepath.Join(a["BONITO_HOME"], "server")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := writeRun(dir, stale); err != nil {
				t.Fatal(err)
			}
			if a.status(t).Running {
				t.Fatal("status believes a stale file")
			}
			if name == "another program" {
				if r := a.run("down"); r.status == 0 || !strings.Contains(r.errOut, "Nothing was stopped") {
					t.Fatalf("down: %+v", r)
				}
			}
			if made := a.up(t); !made.Started || made.URL == stale.URL {
				t.Fatalf("up: %+v", made)
			}
		})
	}
}

func TestUpSaysWhyItFailed(t *testing.T) {
	a := newComputer(t)
	dir := filepath.Join(a["BONITO_HOME"], "server")
	if err := os.MkdirAll(filepath.Join(dir, "bonito.db"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, logFile), bytes.Repeat([]byte("old\n"), maxLog/4+1), 0o600); err != nil {
		t.Fatal(err)
	}
	r := a.run("up")
	if r.status != 1 || !strings.Contains(r.errOut, "stopped while starting") || !strings.Contains(r.errOut, "cannot open the database") || strings.Contains(r.errOut, "old\n") {
		t.Fatalf("up: %+v", r)
	}
	if info, err := os.Stat(filepath.Join(dir, logFile)); err != nil || info.Size() > maxLog {
		t.Fatalf("the log was not cut: %v %v", info, err)
	}
}

func TestFirstStart(t *testing.T) {
	a := newComputer(t)
	dir := filepath.Join(a["BONITO_HOME"], "server")
	for name, says := range map[string]string{"Design/Marketing": "slashes", strings.Repeat("n", 101): "100"} {
		for _, args := range [][]string{{"up", "--drive", name}, {"serve", "--drive", name}} {
			if r := a.run(args...); r.status == 0 || !strings.Contains(r.errOut, says) || strings.Contains(r.errOut, "stopped while starting") {
				t.Fatalf("%q: %+v", args, r)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "bonito.db")); err == nil {
			t.Fatal("a server was made for a name it refuses")
		}
	}
	// As a start that broke off once it had made the owner.
	s, err := store.Open(dir, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Setup(t.Context(), "Ann", "studio"); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(s.Close(), os.WriteFile(filepath.Join(dir, signInFile), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if made := a.up(t, "--drive", "Good"); made.Drive != "Good" {
		t.Fatalf("up: %+v", made)
	}
	if _, err := os.Stat(filepath.Join(dir, signInFile)); err == nil {
		t.Error("the next start signs in again")
	}
}

func TestShareAndJoin(t *testing.T) {
	a := newComputer(t)
	a.up(t, "--name", "Studio")

	if r := a.run("invite"); r.status == 0 || !strings.Contains(r.errOut, "--yes") || a.status(t).Sharing.Share {
		t.Fatalf("invite shared without asking: %+v", r)
	}
	r := a.ok(t, "invite", "--yes", "--role", "editor")
	if !strings.Contains(r.errOut, "Other computers on this network can now reach this server on port ") || !strings.Contains(r.errOut, "bonito share off") {
		t.Fatalf("invite did not say it shared: %+v", r)
	}
	link := linkIn(t, r.out)
	parsed, err := client.ParseLink(link)
	if err != nil || !strings.HasPrefix(parsed.URL, "https://127.0.0.1:") || parsed.Fingerprint == "" {
		t.Fatalf("link %q: %+v %v", link, parsed, err)
	}
	if r := a.ok(t, "invite"); strings.Contains(r.errOut, "can now reach") {
		t.Fatalf("shared twice: %+v", r)
	}
	shared := a.status(t).Sharing
	if shared == nil || !shared.Share || shared.Fingerprint != parsed.Fingerprint || shared.URL != parsed.URL {
		t.Fatalf("status: %+v", shared)
	}

	wrong := strings.Replace(link, parsed.Fingerprint, strings.Repeat("a", len(parsed.Fingerprint)), 1)
	stranger := newComputer(t)
	if r := stranger.run("join", wrong); r.status == 0 || !strings.Contains(r.errOut, "identity") || len(stranger.config(t).Servers) != 0 {
		t.Fatalf("wrong fingerprint: %+v %+v", r, stranger.config(t).Servers)
	}

	b := newComputer(t)
	r = b.ok(t, "join", "--name", "Bea", link)
	for _, want := range []string{"invites you to Drive as editor", "on the server Studio at https://127.0.0.1:"} {
		if !strings.Contains(r.errOut, want) {
			t.Errorf("join does not say %q: %s", want, r.errOut)
		}
	}
	saved := b.saved(t)
	if saved.Name != "studio" || saved.Fingerprint != parsed.Fingerprint || saved.Drive != "Drive" || b.config(t).Default != "studio/Drive" {
		t.Fatalf("saved %+v, default %q", saved, b.config(t).Default)
	}
	if strings.Contains(r.out+r.errOut, saved.Token) {
		t.Fatal("join printed the token")
	}
	if me := b.me(t); me.User.Name != "Bea" || me.User.Admin {
		t.Fatalf("joined as %+v", me.User)
	}

	// A second invite goes to the same person, without asking who they are.
	a.ok(t, "drive", "create", "Art")
	second := linkIn(t, a.ok(t, "invite", "--drive", "Art", "--role", "viewer").out)
	before := b.me(t).User.ID
	b.ok(t, "join", second)
	if len(b.config(t).Servers) != 1 || b.me(t).User.ID != before {
		t.Fatalf("a known server was joined as someone new: %+v", b.config(t).Servers)
	}
	if got := b.ok(t, "drive", "list").out; !strings.Contains(got, "Art") || !strings.Contains(got, "Drive") {
		t.Fatalf("drives: %s", got)
	}

	// My other computer.
	mine := linkIn(t, a.ok(t, "invite", "--me").out)
	laptop := newComputer(t)
	if r := bonito(laptop, mine+"\n", "join", "-"); r.status != 0 {
		t.Fatalf("a link from the input: %+v", r)
	}
	if on := laptop.status(t).Servers; len(on) != 1 || !on[0].Default || on[0].Fingerprint != laptop.saved(t).Fingerprint {
		t.Fatalf("%+v", on)
	}
	if laptop.me(t).User.ID != a.me(t).User.ID || laptop.saved(t).Drive == "" {
		t.Fatalf("laptop: %+v %+v", laptop.me(t).User, laptop.saved(t))
	}

	r = a.ok(t, "open", "--print")
	if u, err := url.Parse(strings.TrimSpace(r.out)); err != nil || u.Scheme != "http" || u.Host != mustHost(t, a.saved(t).URL) || u.Path != "/signin" || strings.Contains(u.Fragment, ".") {
		t.Fatalf("open here must stay on this computer: %q", r.out)
	}
	var opened string
	old := openBrowser
	openBrowser = func(address string) error { opened = address; return nil }
	defer func() { openBrowser = old }()
	if r := a.ok(t, "open"); r.out != "" || !strings.Contains(opened, "/signin#") {
		t.Fatalf("open: %+v %q", r, opened)
	}
	opened = ""
	a["BONITO_NOBROWSE"] = "1"
	if r := a.ok(t, "open"); opened != "" || !strings.Contains(r.out, "/signin#") {
		t.Fatalf("open with BONITO_NOBROWSE: %+v %q", r, opened)
	}
	delete(a, "BONITO_NOBROWSE")
	openBrowser = func(string) error { return io.ErrClosedPipe }
	if r := a.ok(t, "open"); !strings.Contains(r.out, "/signin#") {
		t.Fatalf("open without a browser: %+v", r)
	}

	if r := a.ok(t, "share", "off"); !strings.Contains(r.out, "Sharing is off") {
		t.Fatalf("share off: %+v", r)
	}
	if _, err := client.New(client.Config{URL: saved.URL, Token: saved.Token, Fingerprint: saved.Fingerprint, Patience: -1}).Me(context.Background()); api.CodeOf(err) != api.CodeUnavailable {
		t.Fatalf("still reachable after share off: %v", err)
	}
	a.ok(t, "share", "on")
	b.me(t)

	// Sharing and the port outlive a restart.
	a.ok(t, "down")
	a.up(t)
	b.me(t)
}

func mustHost(t *testing.T, address string) string {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestLoginApproveAndLogout(t *testing.T) {
	a := newComputer(t)
	a.up(t)
	a.ok(t, "share", "on")
	sharing := a.status(t).Sharing
	b := newComputer(t)

	if r := b.run("login", sharing.URL); r.status == 0 || !strings.Contains(r.errOut, "--trust "+sharing.Fingerprint) {
		t.Fatalf("login without trust: %+v", r)
	}
	if r := b.run("login", sharing.URL, "--trust", strings.Repeat("a", 52)); r.status == 0 || !strings.Contains(r.errOut, "Nothing was sent") {
		t.Fatalf("login with the wrong fingerprint: %+v", r)
	}
	if r := b.run("login", "http://192.0.2.7:7420"); r.status == 0 || !strings.Contains(r.errOut, "--insecure") {
		t.Fatalf("login in the clear: %+v", r)
	}

	login := func(approve ...string) (int, string) {
		t.Helper()
		var errOut safeBuffer
		status := make(chan int, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		env := Env{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: &errOut, Getenv: func(k string) string { return b[k] }}
		go func() {
			status <- run(ctx, env, []string{"login", sharing.URL, "--trust", strings.ToUpper(sharing.Fingerprint)})
		}()
		code := regexp.MustCompile(`bonito approve (\S+)`)
		var found []string
		for found == nil {
			select {
			case s := <-status:
				t.Fatalf("login ended early with %d: %s", s, errOut.String())
			case <-time.After(10 * time.Millisecond):
			}
			found = code.FindStringSubmatch(errOut.String())
		}
		if r := a.run("approve", found[1]); r.status == 0 {
			t.Fatalf("approved with nobody to ask: %+v", r)
		}
		r := a.ok(t, append([]string{"approve", found[1]}, approve...)...)
		return <-status, r.errOut + r.out
	}
	if status, said := login("--refuse"); status == 0 || !strings.Contains(said, "Refused") || len(b.config(t).Servers) != 0 {
		t.Fatalf("refused: %d %s", status, said)
	}
	status, said := login("--yes")
	if status != 0 || !strings.Contains(said, "Address: 127.0.0.1") {
		t.Fatalf("approved: %d %s", status, said)
	}
	if b.saved(t).Fingerprint != sharing.Fingerprint || b.me(t).User.ID != a.me(t).User.ID || b.config(t).Default == "" {
		t.Fatalf("saved %+v", b.saved(t))
	}

	token := b.saved(t)
	agent, err := client.New(clientConfig(token)).CreateToken(context.Background(), api.TokenRequest{Label: "helper", Kind: api.AgentToken})
	if err != nil {
		t.Fatal(err)
	}
	if r := b.ok(t, "logout"); !strings.Contains(r.out, "Signed out") || !strings.Contains(r.out, "agents ended too: helper.") || len(b.config(t).Servers) != 0 {
		t.Fatalf("logout: %+v", r)
	}
	its := token
	its.Token = agent.Secret
	if _, err := client.New(clientConfig(its)).Me(context.Background()); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatalf("its agent still works: %v", err)
	}
	if _, err := client.New(clientConfig(token)).Me(context.Background()); api.CodeOf(err) != api.CodeUnauthorized {
		t.Fatalf("the token still works: %v", err)
	}

	// Nothing else could sign in again. The drives stay mounted then.
	state := filepath.Join(a.config(t).Dir(), mountsFolder, "m1")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (mountRecord{Server: a.saved(t).Name, Folder: "/nowhere", Address: "127.0.0.1:1", state: state}).save(); err != nil {
		t.Fatal(err)
	}
	if r := a.run("logout"); r.status == 0 || !strings.Contains(r.errOut, "--yes") || len(a.config(t).Servers) != 1 {
		t.Fatalf("logout of the only computer: %+v", r)
	}
	if left := mountRecords(a.config(t).Dir()); len(left) != 1 || left[0].Address == "" {
		t.Fatalf("a refused logout touched the mounts: %+v", left)
	}
	if err := os.RemoveAll(state); err != nil {
		t.Fatal(err)
	}

	if status, said := login("--yes"); status != 0 {
		t.Fatalf("approved: %d %s", status, said)
	}
	a.ok(t, "down")
	if r := b.ok(t, "logout"); !strings.Contains(r.out, "could not reach it") || len(b.config(t).Servers) != 0 {
		t.Fatalf("logout while down: %+v", r)
	}
	if r := a.ok(t, "logout"); !strings.Contains(r.out, "is stopped") || strings.Contains(r.out, "could not reach") || len(a.config(t).Servers) != 0 {
		t.Fatalf("logout of the server here, stopped: %+v", r)
	}
}

func TestApproveHeldDelete(t *testing.T) {
	ctx := context.Background()
	a := newComputer(t)
	a.up(t)
	secret := strings.TrimSpace(a.ok(t, "token", "create", "--label", "robot").out)
	agent, err := client.New(client.Config{URL: a.saved(t).URL, Token: secret}).Open(ctx, "Drive")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := client.New(clientConfig(a.saved(t))).Open(ctx, "Drive")
	if err != nil {
		t.Fatal(err)
	}
	hold := func(folder string) string {
		t.Helper()
		var add, remove []api.Op
		for i := range 30 {
			path := fmt.Sprintf("%s/%02d.txt", folder, i)
			add = append(add, api.Op{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 1, Inline: []byte("x")}})
		}
		made, err := owner.Commit(ctx, api.CommitRequest{Key: "add " + folder, Ops: add})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range made.Results {
			remove = append(remove, api.Op{Kind: api.OpDelete, ID: r.Entry.ID, Base: r.Entry.Rev})
		}
		if _, err := agent.Commit(ctx, api.CommitRequest{Key: "remove " + folder, Ops: remove}); api.CodeOf(err) != api.CodeHeld {
			t.Fatalf("not held: %v", err)
		}
		waiting := a.status(t).Servers[0].Drives[0].Waiting
		if len(waiting) != 1 {
			t.Fatalf("status shows %+v", waiting)
		}
		return waiting[0].ID
	}
	count := func() int {
		t.Helper()
		page, err := agent.List(ctx, api.ListOptions{Recursive: true, Glob: "*.txt"})
		if err != nil {
			t.Fatal(err)
		}
		return len(page.Entries)
	}

	if r := a.ok(t, "approve"); !strings.Contains(r.out, "Nothing waits") {
		t.Fatalf("nothing to list: %+v", r)
	}
	id := hold("kept")
	if r := a.ok(t, "approve"); !strings.Contains(r.out, "robot wants to delete 30 files from Drive") || !strings.Contains(r.out, "bonito approve --refuse "+id) {
		t.Fatalf("list: %+v", r)
	}
	if r := a.ok(t, "approve", "--help"); !strings.Contains(r.out, "the files stay") {
		t.Fatalf("help: %+v", r)
	}
	for _, unknown := range []string{"hold_nothing", "Hold-nothing"} {
		if r := a.run("approve", unknown, "--yes"); r.status != ExitNotFound || !strings.Contains(r.errOut, "Nothing with that id") {
			t.Fatalf("%s: %+v", unknown, r)
		}
	}
	if r := a.run("approve", id); r.status == 0 || count() != 30 {
		t.Fatalf("approved with nobody to ask: %+v", r)
	}
	a.ok(t, "approve", id, "--refuse")
	if count() != 30 {
		t.Fatal("refusing deleted files")
	}
	id = hold("gone")
	r := a.ok(t, "approve", id, "--yes")
	if !strings.Contains(r.errOut, "30 files") || !strings.Contains(r.errOut, "gone/00.txt") || count() != 30 {
		t.Fatalf("approve: %+v, %d files", r, count())
	}
	if r := a.run("approve", id, "--yes"); r.status != ExitNotFound {
		t.Fatalf("decided twice: %+v", r)
	}
}

type invitingAccount struct{ *fakeAccount }

func (a invitingAccount) CreateInvite(context.Context, string, api.Role, time.Duration) (api.Invite, error) {
	return a.invites[0], nil
}

func TestInviteRefusesAHostileLink(t *testing.T) {
	// The line is pasted into a shell, so nothing in it may end the quotes.
	code := strings.Repeat("a", 43)
	f := &fakeAccount{drives: drives("docs"), invites: []api.Invite{{URL: "https://h/';x;'/join#" + code}}}
	vars := signedIn(t, f)
	reach := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"share":true}`)
	}))
	defer reach.Close()
	if err := config.Update(func(k string) string { return vars[k] }, func(c *config.Config) error {
		c.Servers[0].URL = reach.URL
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	dial = func(config.Server, string) api.Account { return invitingAccount{f} }
	r := bonito(vars, "", "invite")
	if r.status == 0 || r.out != "" || !strings.Contains(r.errOut, "cannot be trusted") {
		t.Fatalf("got %+v", r)
	}
}

func TestInviteUsage(t *testing.T) {
	for _, args := range []string{"invite --role boss", "invite --me --role viewer", "invite --me --ttl 25h", "invite --ttl -1h", "share maybe", "join", "login", "approve --yes", "approve a b"} {
		if r := bonito(signedIn(t, &fakeAccount{}), "", strings.Fields(args)...); r.status != ExitUsage {
			t.Errorf("%s: %+v", args, r)
		}
	}
}

func TestNewNames(t *testing.T) {
	c := &config.Config{Servers: []config.Server{{Name: "studio"}}}
	for wanted, want := range map[string]string{"Studio": "studio-2", "Ann's Mac / x": "ann-s-mac-x", "\x1b/": "server"} {
		if got := freeName(c, wanted); got != want {
			t.Errorf("%q: %q, want %q", wanted, got, want)
		}
	}
	known := []config.Server{{Name: "a", URL: "https://10.0.0.1:7421", Fingerprint: "abc"}}
	c = &config.Config{Servers: known}
	if _, ok := knownServer(c, "https://10.0.0.9:7421", "ABC"); !ok {
		t.Error("a server that moved is not known by its certificate")
	}
	for _, fingerprint := range []string{"", "other"} {
		if _, ok := knownServer(c, known[0].URL, fingerprint); ok {
			t.Errorf("another server at the same address got the token (%q)", fingerprint)
		}
	}
}

func TestFreeAddress(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	taken := l.Addr().String()
	got, err := freeAddress(taken)
	if err != nil || got == taken || !strings.HasPrefix(got, "127.0.0.1:") {
		t.Fatal(got, err)
	}
}
