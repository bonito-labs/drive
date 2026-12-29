// Package follow drives the real bonito binary through copying, taking over and
// moving a server.
package follow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/cli"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/server"
)

var (
	binary    string
	raceBuild bool // then the bonito that runs is checked for races too
)

const crashExit = 86

// serveUntil exits at one move step without running the server's cleanup.
// A distinct status tells the parent the server reached that step.
func serveUntil(at string) int {
	server.Step = func(name string) {
		if name == at {
			os.Exit(crashExit)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return cli.Main(ctx, os.Args[1:])
}

// The test binary is also a bonito that stops dead at a step of a move.
func TestMain(m *testing.M) {
	if at := os.Getenv("BONITO_TEST_KILL"); at != "" && len(os.Args) > 1 && os.Args[1] == "serve" {
		os.Exit(serveUntil(at))
	}
	dir, err := os.MkdirTemp("", "bonito-follow-")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "bonito")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	code := 1
	args := []string{"build", "-o", binary}
	if raceBuild {
		args = append(args, "-race")
	}
	build := exec.Command("go", append(args, "github.com/bonito-labs/drive/cmd/bonito")...)
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "%s%v\n", out, err)
	} else {
		code = m.Run()
	}
	os.RemoveAll(dir)
	os.Exit(code)
}

// box is one computer with its own home, and at most one server.
type box struct {
	t    *testing.T
	name string
	home string
	addr string
	args []string // of serve
	cmd  *exec.Cmd
	done chan struct{}
	log  bytes.Buffer
	mu   sync.Mutex
}

func freeAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func newBox(t *testing.T, name string, args ...string) *box {
	home, err := os.MkdirTemp("", "bonito-"+name+"-")
	if err != nil {
		t.Fatal(err)
	}
	b := &box{t: t, name: name, home: home, addr: freeAddr(t), args: args}
	// Whatever starts a server here without --listen takes this address.
	if err := os.MkdirAll(b.data(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.data(), "listen"), []byte(b.addr+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		b.run("unmount", "--all")
		b.run("down")
		b.kill()
		if strings.Contains(b.all(), "WARNING: DATA RACE") {
			t.Error(name, "has a data race")
		}
		if t.Failed() {
			t.Logf("log of %s:\n%s", name, b.logged())
		}
		os.RemoveAll(home)
	})
	return b
}

func (b *box) data() string { return filepath.Join(b.home, "bonito", "server") }
func (b *box) url() string  { return "http://" + b.addr }

func (b *box) env() []string {
	return []string{"HOME=" + b.home, "BONITO_HOME=" + filepath.Join(b.home, "bonito"), "BONITO_NOBROWSE=1",
		"USERPROFILE=" + b.home, "TMP=" + b.home, "TEMP=" + b.home, "GOMAXPROCS=" + os.Getenv("GOMAXPROCS"),
		"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR")}
}

func (b *box) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.log.Write(p)
}

func (b *box) all() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.log.String()
}

func (b *box) logged() string {
	s := b.all()
	return s[max(0, len(s)-6000):]
}

func (b *box) start(env ...string) *box {
	b.t.Helper()
	program := binary
	if len(env) > 0 {
		program, _ = os.Executable()
	}
	b.cmd = exec.Command(program, append([]string{"serve", "--listen", b.addr}, b.args...)...)
	b.cmd.Env = append(b.env(), env...)
	b.cmd.Stdout, b.cmd.Stderr = b, b
	if err := b.cmd.Start(); err != nil {
		b.cmd = nil
		b.t.Fatal(err)
	}
	done := make(chan struct{})
	b.done = done
	go func(cmd *exec.Cmd) { cmd.Wait(); close(done) }(b.cmd)
	eventually(b.t, b.name+" answers", func() bool {
		select {
		case <-done:
			b.t.Fatalf("%s stopped while starting:\n%s", b.name, b.logged())
		default:
		}
		return b.run("health", b.addr).status == 0
	})
	return b
}

func (b *box) kill() {
	if b.cmd != nil {
		b.cmd.Process.Kill()
		<-b.done
		b.cmd = nil
	}
}

func (b *box) waitForCrash(step string, move result) {
	b.t.Helper()
	select {
	case <-b.done:
		if code := b.cmd.ProcessState.ExitCode(); code != crashExit {
			b.t.Fatalf("%s exited with status %d before %s:\n%s", b.name, code, step, b.logged())
		}
		b.cmd = nil
	case <-time.After(30 * time.Second):
		b.t.Fatalf("not killed at %s: %+v", step, move)
	}
}

func (b *box) stop() {
	if b.cmd != nil {
		sig := os.Signal(syscall.SIGTERM)
		if runtime.GOOS == "windows" {
			sig = os.Kill // Like bonito down, since Windows has no SIGTERM.
		}
		if err := b.cmd.Process.Signal(sig); err != nil {
			b.t.Fatalf("stop %s: %v", b.name, err)
		}
		select {
		case <-b.done:
		case <-time.After(30 * time.Second):
			b.t.Error(b.name, "did not stop")
			b.kill()
		}
		b.cmd = nil
	}
}

type result struct {
	status   int
	out, err string
}

func (b *box) run(args ...string) result {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = b.env()
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	status := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		status = exit.ExitCode()
	} else if err != nil {
		status = -1
	}
	return result{status, out.String(), errs.String()}
}

func (b *box) ok(args ...string) result {
	b.t.Helper()
	r := b.run(args...)
	if r.status != 0 {
		b.t.Fatalf("%s: bonito %s: %+v", b.name, strings.Join(args, " "), r)
	}
	return r
}

func (b *box) saved() config.Server {
	b.t.Helper()
	c, err := config.Load(func(k string) string {
		if k == "BONITO_HOME" {
			return filepath.Join(b.home, "bonito")
		}
		return ""
	})
	if err != nil {
		b.t.Fatal(err)
	}
	s, _, err := c.Pick("")
	if err != nil {
		b.t.Fatal(err)
	}
	return s
}

func (b *box) state() server.State {
	b.t.Helper()
	var state server.State
	if err := server.Local(context.Background(), b.data(), b.url(), "state", nil, &state, nil); err != nil {
		b.t.Fatal(b.name, err)
	}
	return state
}

// link is the line that signs another computer in to this server.
func (b *box) link() string {
	b.t.Helper()
	made, err := client.SignInLink(context.Background(), clientOf(b.saved()), time.Hour)
	if err != nil {
		b.t.Fatal(err)
	}
	return made.URL
}

// signIn saves a sign-in as `bonito join` does, and makes no folder.
func (b *box) signIn(line string) {
	b.t.Helper()
	link, err := client.ParseLink(line)
	if err != nil {
		b.t.Fatal(err)
	}
	cfg := client.Config{URL: link.URL, Fingerprint: link.Fingerprint}
	token, err := client.Redeem(context.Background(), cfg, link.Code, b.name)
	if err != nil {
		b.t.Fatal(err)
	}
	err = config.Update(func(k string) string {
		if k == "BONITO_HOME" {
			return filepath.Join(b.home, "bonito")
		}
		return ""
	}, func(c *config.Config) error {
		c.Set(config.Server{Name: "local", URL: link.URL, Fingerprint: link.Fingerprint, Token: token.Secret})
		return nil
	})
	if err != nil {
		b.t.Fatal(err)
	}
}

func (b *box) followLine() string {
	b.t.Helper()
	out := strings.TrimSpace(b.ok("follow", "add", "--yes").out)
	line, ok := strings.CutPrefix(strings.TrimSuffix(out, "'"), "bonito follow '")
	if !ok {
		b.t.Fatalf("not a follow line: %q", out)
	}
	return line
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(2 * time.Minute); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never:", what)
		}
	}
}

func drive(t *testing.T, cfg client.Config) api.Drive {
	t.Helper()
	ctx := context.Background()
	a := client.New(cfg)
	drives, err := a.Drives(ctx)
	if err != nil || len(drives) == 0 {
		t.Fatal(drives, err)
	}
	d, err := a.Open(ctx, drives[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func clientOf(s config.Server) client.Config {
	return client.Config{URL: s.URL, Token: s.Token, Fingerprint: s.Fingerprint}
}

func put(ctx context.Context, d api.Drive, path string, data []byte) error {
	content, err := client.Upload(ctx, d, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	_, err = d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: path, Content: content}}})
	return err
}

// body is what a file has, which its path says. Some are large enough to be
// blocks of their own.
func body(path string) []byte {
	var n int
	fmt.Sscanf(path[strings.LastIndexByte(path, '-')+1:], "%d", &n)
	if n%7 == 3 {
		return bytes.Repeat([]byte(path+"\n"), 100<<10/len(path))
	}
	return []byte(path + "\n")
}

// writers keep saving new files and remember which were answered.
type writers struct {
	mu      sync.Mutex
	acked   map[string]time.Time
	failed  []string
	longest time.Duration // between two answers to one writer
	stop    context.CancelFunc
	done    sync.WaitGroup
}

func write(d api.Drive, n int, prefix string) *writers {
	ctx, cancel := context.WithCancel(context.Background())
	w := &writers{acked: map[string]time.Time{}, stop: cancel}
	for i := range n {
		w.done.Go(func() {
			last := time.Now()
			for j := 0; ctx.Err() == nil; j++ {
				path := fmt.Sprintf("%s%d/f-%d", prefix, i, j)
				err := put(context.Background(), d, path, body(path))
				w.mu.Lock()
				if err != nil {
					w.failed = append(w.failed, path+": "+err.Error())
				} else {
					w.acked[path] = time.Now()
					w.longest = max(w.longest, time.Since(last))
					last = time.Now()
				}
				w.mu.Unlock()
				select {
				case <-ctx.Done():
				case <-time.After(5 * time.Millisecond):
				}
			}
		})
	}
	return w
}

func (w *writers) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.acked)
}

func (w *writers) end() {
	w.stop()
	w.done.Wait()
}

func files(t *testing.T, d api.Drive) map[string]api.Entry {
	t.Helper()
	all := map[string]api.Entry{}
	opt := api.ListOptions{Recursive: true}
	for {
		page, err := d.List(context.Background(), opt)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Entries {
			if e.Kind == api.File {
				all[e.Path] = e
			}
		}
		if opt.Cursor = page.Cursor; opt.Cursor == "" {
			return all
		}
	}
}

// has checks that every file of want is there with its content.
func has(t *testing.T, d api.Drive, want []string) {
	t.Helper()
	all := files(t, d)
	lost := 0
	for i, path := range want {
		e, ok := all[path]
		if !ok {
			lost++
			if lost < 5 {
				t.Error("lost:", path)
			}
			continue
		}
		if i%23 != 0 {
			continue
		}
		m, err := d.Manifest(context.Background(), e.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(client.NewReader(context.Background(), d, m))
		if err != nil || !bytes.Equal(got, body(path)) {
			t.Error("damaged:", path, err)
		}
	}
	if lost > 0 {
		t.Fatalf("%d of %d answered writes are lost", lost, len(want))
	}
}

// A follower under constant writes, with each side killed at random, then
// taking over.
func TestFollowAndTakeOver(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	a := newBox(t, "leader", "--lan", "127.0.0.1:0").start()
	b := newBox(t, "follower").start()
	// The second box's own new server is empty, so it can turn into a copy.
	line := a.followLine()
	b.stop()
	os.RemoveAll(b.data())
	os.MkdirAll(b.data(), 0o700)
	os.WriteFile(filepath.Join(b.data(), "listen"), []byte(b.addr+"\n"), 0o600)
	b.ok("follow", line, "--yes")
	t.Cleanup(func() { b.run("down") })

	// Another computer of the owner, which will need bonito use.
	other := newBox(t, "laptop")
	other.signIn(a.link())

	d := drive(t, clientOf(a.saved()))
	w := write(d, 3, "w")
	defer w.end()
	// b runs in the background from here on; take it over as this test's.
	b.ok("down")
	b.start()
	rounds := 6
	for i := range rounds {
		time.Sleep(time.Duration(500+rand.IntN(1500)) * time.Millisecond)
		victim := []*box{a, b}[rand.IntN(2)]
		victim.kill()
		time.Sleep(time.Duration(rand.IntN(700)) * time.Millisecond)
		victim.start()
		t.Log(i, "killed", victim.name, "writes answered so far:", w.count())
	}
	w.mu.Lock()
	var before []string
	for path := range w.acked {
		before = append(before, path)
	}
	w.mu.Unlock()
	marked := time.Now()
	eventually(t, "a round after the mark", func() bool {
		s := b.state()
		return s.Copy != nil && s.Copy.Whole && s.Copy.Last.After(marked.Add(2*time.Second))
	})
	if s := a.state(); len(s.Followers) != 1 || !s.Followers[0].Connected {
		t.Fatalf("the leader does not see its follower: %+v", s.Followers)
	}
	t.Log(strings.TrimSpace(b.ok("status").out))
	if r := b.ok("up"); !strings.Contains(r.out, "Following: ") {
		t.Errorf("up on a follower says %q", r.out)
	}
	a.kill() // for good
	w.end()

	if r := b.run("follow", "--take-over"); r.status == 0 {
		t.Fatal("took over without being asked to")
	}
	r := b.ok("follow", "--take-over", "--yes")
	t.Log(strings.TrimSpace(r.err + r.out))
	if s := b.state(); s.Role != server.Leader {
		t.Fatal(s.Role)
	}
	// The same token, at the new address.
	other.ok("use", b.url(), "--yes")
	d = drive(t, clientOf(other.saved()))
	has(t, d, before)
	t.Log("answered before the last round:", len(before), "answered in all:", w.count(), "on the new server:", len(files(t, d)))
	if err := put(context.Background(), d, "after/f-1", body("after/f-1")); err != nil {
		t.Fatal(err)
	}
	verify := b.ok("admin", "verify")
	t.Log(strings.TrimSpace(verify.out + verify.err))
}

// move and its retries, between two real servers with clients at work.
func TestMoveUnderWrites(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	mounted := os.Getenv("BONITO_TEST_MOUNT") == "1"
	a := newBox(t, "old")
	if mounted {
		a.ok("up", "--listen", a.addr)
	} else {
		a.start()
	}
	b := newBox(t, "new", "--lan", "127.0.0.1:0").start()
	laptop := newBox(t, "laptop")
	laptop.signIn(a.link())
	// Off during the move.
	asleep := newBox(t, "asleep")
	asleep.signIn(a.link())

	d := drive(t, clientOf(a.saved()))
	var want []string
	for i := 0; i < 2000; i += 200 {
		req := api.CommitRequest{Key: api.NewKey()}
		for j := i; j < i+200; j++ {
			path := fmt.Sprintf("seed%d/f-%d", i/200, j)
			content, err := client.Upload(context.Background(), d, bytes.NewReader(body(path)), int64(len(body(path))))
			if err != nil {
				t.Fatal(err)
			}
			req.Ops = append(req.Ops, api.Op{Kind: api.OpPut, Path: path, Content: content})
			want = append(want, path)
		}
		if _, err := d.Commit(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	var saves sync.Map
	config := clientOf(laptop.saved())
	config.Moved = func(url, fingerprint string) { saves.Store(url, fingerprint) }
	one := write(d, 1, "one")
	two := write(drive(t, config), 1, "two")
	defer one.end()
	defer two.end()

	var inFolder []string
	var folderDone sync.WaitGroup
	folderStop := make(chan struct{})
	if mounted {
		folder := a.folder()
		folderDone.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-folderStop:
					return
				case <-time.After(20 * time.Millisecond):
				}
				path := fmt.Sprintf("mounted-%d", i)
				if err := os.WriteFile(filepath.Join(folder, path), body(path), 0o644); err != nil {
					t.Error("writing in the folder:", err)
					return
				}
				inFolder = append(inFolder, path)
			}
		})
	}
	time.Sleep(2 * time.Second)

	link := b.link()
	if !strings.HasPrefix(link, "https://") {
		t.Fatal("the new server has no certificate to pin:", link)
	}
	if r := a.run("move", link); r.status == 0 {
		t.Fatal("moved without being asked to")
	}
	before := one.count() + two.count()
	start := time.Now()
	r := a.ok("move", link, "--yes")
	t.Logf("move took %.1f s, %d writes were answered meanwhile:\n%s%s", time.Since(start).Seconds(), one.count()+two.count()-before, r.err, r.out)
	time.Sleep(3 * time.Second)
	close(folderStop)
	folderDone.Wait()
	one.end()
	two.end()

	if len(one.failed)+len(two.failed) > 0 {
		t.Error("writes failed:", one.failed, two.failed)
	}
	saved := laptop.saved()
	if at := b.state().URL; saved.URL == a.url() {
		// Its own file is what the hook of this test's client did not write.
		laptop.ok("ls")
		saved = laptop.saved()
		if saved.URL != at || saved.Fingerprint == "" {
			t.Fatalf("the laptop did not save the new address: %+v, want %s", saved, at)
		}
	}
	if _, ok := saves.Load(saved.URL); !ok {
		t.Error("the client did not say where the server went")
	}
	now := drive(t, clientOf(saved))
	for path := range one.acked {
		want = append(want, path)
	}
	for path := range two.acked {
		want = append(want, path)
	}
	if mounted {
		eventually(t, "the folder's files arrive", func() bool {
			all := files(t, now)
			return !slices.ContainsFunc(inFolder, func(p string) bool { _, ok := all[p]; return !ok })
		})
		want = append(want, inFolder...)
	}
	has(t, now, want)
	info, err := now.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Ten commits of seeds, and one for each answered write: none landed twice.
	if !mounted && info.Seq != int64(10+len(one.acked)+len(two.acked)) {
		t.Errorf("%d commits for %d answered writes", info.Seq-10, len(one.acked)+len(two.acked))
	}
	t.Logf("answered: %d + %d, all on the new server (%d files). Longest wait for one answer: %v and %v. From the folder: %d.",
		len(one.acked), len(two.acked), len(files(t, now)), one.longest.Round(time.Millisecond), two.longest.Round(time.Millisecond), len(inFolder))

	// The old one only says where to, and says who has not come.
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Get(a.url() + "/a/page?x=1")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if to := resp.Header.Get("Location"); resp.StatusCode != http.StatusFound || to != b.state().URL+"/a/page?x=1" {
		t.Error("a page of the old server:", resp.Status, to)
	}
	if s := a.state(); s.Role != server.Moved || !s.Told {
		t.Fatalf("%+v", s)
	}
	status := a.ok("status").out
	t.Log(strings.TrimSpace(status))
	if s := a.state(); len(s.NotCome) != 1 || !strings.Contains(status, "Not come to the new server yet (1)") {
		t.Errorf("who has not come: %+v", s.NotCome)
	}
	asleep.ok("ls")
	if s := a.state(); len(s.NotCome) != 0 || asleep.saved().URL != b.state().URL {
		t.Errorf("after it came: %+v, saved %s", s.NotCome, asleep.saved().URL)
	}
	// Also after the old one restarts.
	a.stop()
	if mounted {
		a.run("down")
	}
	a.start()
	if s := a.state(); s.Role != server.Moved {
		t.Fatal(s.Role)
	}
	if r := a.ok("up"); !strings.Contains(r.out, "Moved to: ") {
		t.Errorf("up on a server that moved says %q", r.out)
	}
	if _, err := client.New(client.Config{URL: a.url(), Token: saved.Token}).Me(context.Background()); err != nil {
		t.Fatal("a client that starts at the old address:", err)
	}
	b.ok("admin", "verify")
}

func (b *box) folder() string {
	b.t.Helper()
	var report struct {
		Mounts []struct{ Folder string } `json:"mounts"`
	}
	if err := json.Unmarshal([]byte(b.ok("status", "--json").out), &report); err != nil || len(report.Mounts) == 0 {
		b.t.Fatal("no folder is mounted", err)
	}
	return report.Mounts[0].Folder
}

// If the target dies before copying anything, the old server still leads
// with all its files after both restart.
func TestMoveInterruptedBeforeCopy(t *testing.T) {
	const step = "target-follows"
	a := newBox(t, "old").start()
	b := newBox(t, "new").start("BONITO_TEST_KILL=" + step)
	d := drive(t, clientOf(a.saved()))
	const path = "before/f-1"
	if err := put(context.Background(), d, path, body(path)); err != nil {
		t.Fatal(err)
	}
	first := a.run("move", b.link(), "--yes")
	b.waitForCrash(step, first)
	if first.status != cli.ExitFailed {
		t.Fatalf("move with a stopped target: %+v", first)
	}
	a.stop()
	a.start()
	b.start()
	if old, new := a.state().Role, b.state().Role; old != server.Leader || new != server.Follower {
		t.Fatalf("after restart: old is %s, new is %s", old, new)
	}
	has(t, d, []string{path})
}

// Either side is killed at each step of the hand-over. After the retry exactly
// one leads.
func TestMoveKilledAtEachStep(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	for _, at := range []struct{ side, step string }{
		{"old", "frozen"}, {"old", "moved"}, {"old", "led"},
		{"new", "target-follows"}, {"new", "target-takes"}, {"new", "target-leads"},
	} {
		t.Run(at.side+"-"+at.step, func(t *testing.T) {
			a, b := newBox(t, "old"), newBox(t, "new")
			kill := "BONITO_TEST_KILL=" + at.step
			if at.side == "old" {
				a.start(kill)
				b.start()
			} else {
				a.start()
				b.start(kill)
			}
			saved := a.saved()
			d := drive(t, clientOf(saved))
			var want []string
			for i := range 30 {
				path := fmt.Sprintf("x/f-%d", i)
				if err := put(context.Background(), d, path, body(path)); err != nil {
					t.Fatal(err)
				}
				want = append(want, path)
			}
			link := b.link()
			first := a.run("move", link, "--yes")
			victim := a
			if at.side == "new" {
				victim = b
			}
			victim.waitForCrash(at.step, first)
			victim.start()

			// Never two that lead with the same data.
			oldLeads := a.state().Role == server.Leader
			if oldLeads && b.state().Role == server.Leader && b.run("ls").status == 0 {
				if _, err := client.New(client.Config{URL: b.url(), Token: saved.Token}).Me(context.Background()); err == nil {
					t.Fatal("both lead")
				}
			}
			if oldLeads {
				path := "y/f-1"
				if err := put(context.Background(), d, path, body(path)); err != nil {
					t.Fatal("the old server does not go on:", err)
				}
				want = append(want, path)
				a.ok("move", link, "--yes")
			}
			eventually(t, "the new one leads and the old one knows", func() bool {
				old, new := a.state(), b.state()
				return old.Role == server.Moved && old.Told && new.Role == server.Leader
			})
			now := drive(t, client.Config{URL: b.url(), Token: saved.Token})
			has(t, now, want)
			if err := put(context.Background(), d, "z/f-1", body("z/f-1")); err != nil {
				t.Fatal("the client of the old address:", err)
			}
			has(t, now, append(want, "z/f-1"))
		})
	}
}

func TestMoveUndo(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	a, b := newBox(t, "old", "--lan", "127.0.0.1:0").start(), newBox(t, "new").start()
	saved := a.saved()
	saved.URL, saved.Fingerprint = a.url(), ""
	a.ok("move", b.link(), "--yes")
	// A moved server that was shared still starts.
	a.stop()
	a.start()
	b.stop()
	if r := a.run("move", "--undo"); r.status == 0 {
		t.Fatal("undone without being asked to")
	}
	r := a.ok("move", "--undo", "--yes")
	t.Log(r.err)
	if err := put(context.Background(), drive(t, clientOf(saved)), "back/f-1", body("back/f-1")); err != nil {
		t.Fatal(err)
	}
	// And it can move again, to another one.
	c := newBox(t, "third").start()
	a.ok("move", c.link(), "--yes")
	has(t, drive(t, client.Config{URL: c.url(), Token: saved.Token}), []string{"back/f-1"})
}

// A follower's secret does nothing else, and ends at once when removed.
func TestFollowerSecret(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	a, b := newBox(t, "leader").start(), newBox(t, "follower").start()
	b.ok("follow", a.followLine(), "--yes")
	eventually(t, "a whole copy", func() bool { s := b.state(); return s.Copy != nil && s.Copy.Whole })
	var from struct{ Secret string }
	data, err := os.ReadFile(filepath.Join(b.data(), "follow-from.json"))
	if err != nil || json.Unmarshal(data, &from) != nil || from.Secret == "" {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/me", "/v1/drives", "/v1/tokens", "/v1/users", "/v1/server", "/v1/local/state", "/v1/copy/move"} {
		if status := ask(t, a.url()+path, from.Secret, nil); status != 401 && status != 403 {
			t.Error(path, status)
		}
	}
	// The leader keeps only a hash of it.
	for _, name := range []string{"bonito.db", "bonito.db-wal"} {
		if stored, _ := os.ReadFile(filepath.Join(a.data(), name)); bytes.Contains(stored, []byte(from.Secret)) {
			t.Error("the secret is in", name)
		}
	}
	list := a.ok("follow", "list").out
	t.Log(list)
	id := a.state().Followers[0].ID
	at := time.Now()
	a.ok("follow", "remove", id)
	eventually(t, "cut", func() bool { s := b.state(); return s.Following != nil && !s.Following.Connected })
	t.Log("cut after", time.Since(at).Round(time.Millisecond), b.state().Following.Problem)
	count := b.state().Copy.Count
	d := drive(t, clientOf(a.saved()))
	if err := put(context.Background(), d, "late/f-1", body("late/f-1")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	if now := b.state().Copy.Count; now != count {
		t.Error("a removed follower still got", now-count)
	}
	if status := ask(t, a.url()+"/v1/copy", from.Secret, http.Header{"Upgrade": {"bonito-copy"}, "Connection": {"Upgrade"}}); status != 401 {
		t.Error("the removed secret connects:", status)
	}
}

func ask(t *testing.T, url, token string, header http.Header) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestCopyAddressesAgainstHostileCallers(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	a := newBox(t, "server").start()
	owner := a.saved()
	ctx := context.Background()
	account := client.New(clientOf(owner))
	d := drive(t, clientOf(owner))
	if err := put(ctx, d, "mine/f-1", body("mine/f-1")); err != nil {
		t.Fatal(err)
	}
	info, err := d.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	invite, err := account.CreateInvite(ctx, info.ID, api.Editor, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	link, err := client.ParseLink(invite.URL)
	if err != nil {
		t.Fatal(err)
	}
	joined, err := client.Join(ctx, client.Config{URL: a.url()}, link.Code, "Eve", "eve's")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := account.CreateToken(ctx, api.TokenRequest{Label: "agent", Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Write: true}}})
	if err != nil {
		t.Fatal(err)
	}
	upgrade := http.Header{"Upgrade": {"bonito-copy"}, "Connection": {"Upgrade"}}
	for name, token := range map[string]string{"stranger": "", "a user": joined.Token.Secret, "an agent": agent.Secret, "the owner": owner.Token} {
		for _, path := range []string{"/v1/copy", "/v1/copy/move", "/v1/local/state"} {
			status := ask(t, a.url()+path, token, upgrade)
			// The owner may move here only while nothing is here.
			if status != 401 && status != 403 && !(name == "the owner" && path == "/v1/copy/move" && status == 409) {
				t.Error(name, path, status)
			}
		}
	}

	post := func(body io.Reader) int {
		resp, err := http.Post(a.url()+"/v1/copy/join", "application/json", body)
		if err != nil {
			return 0
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if status := post(strings.NewReader(`{"code":"guess","name":"x"}`)); status != 401 {
		t.Error("a wrong code:", status)
	}
	if status := post(bytes.NewReader(append([]byte(`{"code":"`), bytes.Repeat([]byte("a"), 8<<20)...))); status != 413 && status != 0 {
		t.Error("a huge request:", status)
	}
	limited := false
	for range 100 {
		limited = limited || post(strings.NewReader(`{"code":"guess","name":"x"}`)) == 429
	}
	if !limited {
		t.Error("guesses are not limited")
	}
	for name, start := range map[string]string{
		"slow headers": "GET /v1/copy HTTP/1.1\r\nHost: x\r\n",
		"slow body":    "POST /v1/copy/join HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 500\r\n\r\n{",
		"slow nothing": "POST /v1/copy/nothing HTTP/1.1\r\nHost: x\r\nContent-Length: 500\r\n\r\n{",
	} {
		conn, err := net.Dial("tcp", a.addr)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Now()
		io.WriteString(conn, start)
		conn.SetReadDeadline(at.Add(40 * time.Second))
		_, err = io.ReadAll(conn)
		conn.Close()
		if e, ok := err.(net.Error); ok && e.Timeout() {
			t.Error(name, "is waited for without end")
		}
		t.Log(name, "ended after", time.Since(at).Round(time.Second))
	}

	// The local key alone is not enough through a proxy.
	key, err := os.ReadFile(filepath.Join(a.data(), "local.key"))
	if err != nil {
		t.Fatal(err)
	}
	if status := ask(t, a.url()+"/v1/local/state", string(key), http.Header{"X-Forwarded-For": {"203.0.113.9"}}); status != 403 {
		t.Error("forwarded:", status)
	}

	// Nothing moves to a server that is in use.
	c := newBox(t, "other").start()
	if err := put(ctx, drive(t, clientOf(c.saved())), "theirs/f-1", body("theirs/f-1")); err != nil {
		t.Fatal(err)
	}
	r := c.run("move", a.link(), "--yes")
	if r.status == 0 || !strings.Contains(r.err, "files or other people") {
		t.Errorf("moved onto a server in use: %+v", r)
	}
	t.Log(strings.TrimSpace(r.err))
	has(t, d, []string{"mine/f-1"})
	if a.state().Role != server.Leader || c.state().Role != server.Leader {
		t.Fatal(a.state().Role, c.state().Role)
	}
	if r := c.run("move", "http://example.com/signin#"+strings.Repeat("a", 43), "--yes"); r.status == 0 || !strings.Contains(r.err, "not encrypted") {
		t.Errorf("an unencrypted move: %+v", r)
	}
	if r := a.run("move", a.link(), "--yes"); r.status == 0 {
		t.Errorf("moved to itself: %+v", r)
	}
	if a.state().Role != server.Leader {
		t.Fatal(a.state().Role)
	}
}

// A follower goes with a server that moves. With nothing running it can still
// take over.
func TestFollowerGoesWithAMove(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	a, b, c := newBox(t, "old").start(), newBox(t, "new").start(), newBox(t, "follower")
	c.ok("follow", a.followLine(), "--yes")
	saved := a.saved()
	eventually(t, "a whole copy", func() bool { s := c.state(); return s.Copy != nil && s.Copy.Whole })
	a.ok("move", b.link(), "--yes")
	eventually(t, "the follower goes to the new server", func() bool {
		s := c.state()
		return s.From == b.url() && s.Following.Connected
	})
	marked := time.Now()
	d := drive(t, client.Config{URL: b.url(), Token: saved.Token})
	if err := put(context.Background(), d, "after/f-1", body("after/f-1")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the new write is copied", func() bool { return c.state().Copy.Last.After(marked.Add(2 * time.Second)) })
	// Again starts over and fills.
	c.ok("follow", "--again", "--yes")
	eventually(t, "a whole copy again", func() bool { s := c.state(); return s.Copy.Whole && s.Following.Connected })
	b.kill()
	c.ok("down")
	c.ok("follow", "--take-over", "--yes", "--end-agents")
	has(t, drive(t, client.Config{URL: c.url(), Token: saved.Token}), []string{"after/f-1"})
}
