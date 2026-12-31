package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/mcp"
	"github.com/bonito-labs/drive/internal/server"
	"github.com/bonito-labs/drive/internal/store"
)

// desk is a computer signed in to a real server with one drive, team.
type desk struct {
	t     *testing.T
	vars  map[string]string
	url   string
	owner api.Account
	drive api.Drive
	store *store.Store
}

func newDesk(t *testing.T) *desk {
	t.Helper()
	s, err := server.New(server.Config{Data: t.TempDir(), Name: "test", MCP: mcp.Handler})
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(s)
	t.Cleanup(func() { web.Close(); s.Close() })
	made, err := s.Store.Setup(t.Context(), "Ada", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	d := &desk{t: t, url: web.URL, store: s.Store, vars: map[string]string{"HOME": home, "USERPROFILE": home, "BONITO_HOME": filepath.Join(home, "bonito")}}
	if d.owner, err = s.Account(made.Secret); err != nil {
		t.Fatal(err)
	}
	info, err := d.owner.CreateDrive(t.Context(), "team")
	if err != nil {
		t.Fatal(err)
	}
	if d.drive, err = d.owner.Open(t.Context(), info.ID); err != nil {
		t.Fatal(err)
	}
	if err := config.Update(d.getenv, func(c *config.Config) error {
		c.Set(config.Server{Name: "local", URL: web.URL, Token: made.Secret})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return d
}

func (d *desk) getenv(k string) string { return d.vars[k] }

// run fails the test when a secret is shown, except where one is asked for.
func (d *desk) run(args ...string) result {
	d.t.Helper()
	r := bonito(d.vars, "", args...)
	if strings.Contains(r.out+r.errOut, "bon_") && (len(args) < 2 || args[1] != "sandbox") {
		d.t.Fatalf("a secret is shown:\n%s%s", r.out, r.errOut)
	}
	return r
}

func (d *desk) ok(args ...string) result {
	d.t.Helper()
	r := d.run(args...)
	if r.status != 0 {
		d.t.Fatalf("%v: %+v", args, r)
	}
	return r
}

func (d *desk) fails(has string, args ...string) {
	d.t.Helper()
	if r := d.run(args...); r.status == 0 || !strings.Contains(r.errOut, has) {
		d.t.Fatalf("%v: want %q, got %+v", args, has, r)
	}
}

// agents lists the tokens that are not the person's own.
func (d *desk) agents() []api.TokenInfo {
	d.t.Helper()
	all, err := d.owner.Tokens(d.t.Context())
	if err != nil {
		d.t.Fatal(err)
	}
	var out []api.TokenInfo
	for _, t := range all {
		if t.Kind != api.DeviceToken {
			out = append(out, t)
		}
	}
	return out
}

func (d *desk) access(agent string) agentAccess {
	d.t.Helper()
	c, err := config.Load(d.getenv)
	if err != nil {
		d.t.Fatal(err)
	}
	a, err := loadAccess(c, agent)
	if err != nil {
		d.t.Fatal(err)
	}
	return a
}

// ask runs one tool the way an agent would.
func (d *desk) ask(agent, tool string, args map[string]any) string {
	d.t.Helper()
	call, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	in := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"claude-code","version":"1"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
` + string(call) + "\n"
	r := bonito(d.vars, in, "mcp", "--agent", agent)
	if r.status != 0 {
		d.t.Fatalf("%+v", r)
	}
	lines := strings.Split(strings.TrimSpace(r.out), "\n")
	var reply struct {
		Result struct {
			Content []struct{ Text string }
		}
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &reply); err != nil {
		d.t.Fatalf("%v: %s", err, r.out)
	}
	text := ""
	for _, c := range reply.Result.Content {
		text += c.Text + "\n"
	}
	return text
}

func (d *desk) saved(agent string, path string) {
	d.t.Helper()
	if got := d.ask(agent, "write", map[string]any{"path": path, "content": "x"}); !strings.Contains(got, "Created "+path) {
		d.t.Fatalf("got %q", got)
	}
}

func files(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			fmt.Fprintln(&b, p)
			return err
		}
		data, err := os.ReadFile(p)
		fmt.Fprintf(&b, "%s %q\n", p, data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestConnectAndDisconnect(t *testing.T) {
	d := newDesk(t)
	home := d.vars["HOME"]
	mustWrite(t, filepath.Join(home, ".claude.json"), `{"theme": "dark"}`)
	if err := os.Mkdir(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	before := files(t, home)

	d.fails("Add --yes", "connect", "claude")
	d.ok("connect", "claude", "--dry-run")
	if files(t, home) != before || len(d.agents()) != 0 {
		t.Fatal("something changed before a person agreed")
	}

	r := d.ok("connect", "claude", "--yes")
	if !strings.Contains(r.out, "Connected Claude Code.") || !strings.Contains(r.errOut, `"bonito": {`) {
		t.Fatalf("%+v", r)
	}
	settings, _ := os.ReadFile(filepath.Join(home, ".claude.json"))
	if strings.Contains(string(settings), "bon_") || !strings.Contains(string(settings), `"--agent"`) || !strings.Contains(string(settings), "BONITO_HOME") {
		t.Fatalf("settings: %s", settings)
	}
	if info, err := os.Stat(filepath.Join(home, "bonito", "agents", "claude.json")); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", info, err)
	}
	made := d.agents()
	if len(made) != 1 || made[0].Label != "Claude Code" || made[0].Kind != api.AgentToken || len(made[0].Grants) != 1 || !made[0].Grants[0].Write {
		t.Fatalf("tokens: %+v", made)
	}
	d.saved("claude", "a.md")
	if e, err := d.drive.Stat(t.Context(), "a.md"); err != nil || e.Actor.Label != "Claude Code" || !strings.HasPrefix(e.Actor.Session, "claude-code-") {
		t.Fatalf("%+v %v", e, err)
	}
	if r := d.ok("connect", "claude", "--yes"); !strings.Contains(r.out, "already connected") || len(d.agents()) != 1 {
		t.Fatalf("%+v %v", r, d.agents())
	}
	if r := d.ok("connect", "--json"); !strings.Contains(r.out, `"connected": true`) {
		t.Fatalf("%+v", r)
	}

	if _, err := d.owner.RevokeToken(t.Context(), made[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := d.ask("claude", "list", nil); !strings.Contains(got, "bonito connect") {
		t.Fatalf("got %q", got)
	}
	d.ok("connect", "claude", "--yes")
	d.saved("claude", "b.md")

	d.ok("disconnect", "claude", "--yes")
	if after := files(t, home); after != before {
		t.Fatalf("left behind:\n%s\nbefore:\n%s", after, before)
	}
	if left := d.agents(); len(left) != 0 {
		t.Fatalf("its token still works: %+v", left)
	}
	if r := d.ok("disconnect", "claude", "--yes"); !strings.Contains(r.out, "not connected") {
		t.Fatalf("%+v", r)
	}
	if got := d.ask("claude", "list", nil); !strings.Contains(got, "Run bonito connect claude") {
		t.Fatalf("got %q", got)
	}
}

func TestReconnectReportsKeptSkill(t *testing.T) {
	d := newDesk(t)
	d.ok("connect", "claude", "--yes")
	token := d.access("claude").TokenID
	const status = "Claude Code is already connected.\n"
	if r := d.ok("connect", "claude", "--yes"); r.out != status || r.errOut != "" {
		t.Fatalf("unedited skill: %+v", r)
	}

	home := d.vars["HOME"]
	path := filepath.Join(home, ".claude", "skills", "bonito", "SKILL.md")
	skill, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, path, string(skill)+"my note\n")
	before := files(t, home)
	r := d.ok("connect", "claude", "--yes")
	if r.out != status || !strings.Contains(r.errOut, path) || !strings.Contains(r.errOut, "kept") || strings.Count(r.errOut, "\n") != 1 {
		t.Errorf("edited skill: %+v", r)
	}
	if files(t, home) != before {
		t.Error("reconnecting changed the skill or settings")
	}
	if agents := d.agents(); len(agents) != 1 || agents[0].ID != token {
		t.Error("reconnecting changed the agent's token")
	}
}

func TestConnectLimitsTheAgent(t *testing.T) {
	d := newDesk(t)
	d.ok("connect", "codex", "--yes")
	d.saved("codex", "docs/a.md")
	first := d.access("codex")
	d.ok("connect", "codex", "--yes", "--folder", "docs", "--read-only")
	if now := d.agents(); len(now) != 1 || now[0].ID == first.TokenID {
		t.Fatalf("the wider token still works: %+v", now)
	}
	if got := d.ask("codex", "read", map[string]any{"path": "docs/a.md"}); !strings.Contains(got, "1\tx") {
		t.Fatalf("got %q", got)
	}
	if got := d.ask("codex", "write", map[string]any{"path": "docs/b.md", "content": "x"}); strings.Contains(got, "Created") {
		t.Fatalf("got %q", got)
	}

	d.ok("connect", "codex", "--yes", "--name", "second")
	if len(d.agents()) != 2 {
		t.Fatalf("%+v", d.agents())
	}
	d.saved("codex.second", "b.md")
	d.ok("disconnect", "codex", "--yes")
	d.saved("codex.second", "c.md")
}

func TestConnectWithAGivenToken(t *testing.T) {
	d := newDesk(t)
	info, _ := d.drive.Info(t.Context())
	made, err := d.owner.CreateToken(t.Context(), api.TokenRequest{Label: "From the console", Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Write: true}}})
	if err != nil {
		t.Fatal(err)
	}
	c, _ := config.Load(d.getenv)
	d.fails("for a computer", "connect", "cursor", "--yes", "--url", d.url, "--token", c.Servers[0].Token)
	d.fails("go together", "connect", "cursor", "--yes", "--token", made.Secret)
	d.fails("not encrypted", "connect", "cursor", "--yes", "--url", "http://drive.example.com", "--token", made.Secret)
	d.fails("does not accept that token", "connect", "cursor", "--yes", "--url", d.url, "--token", "bon_wrong")
	d.ok("connect", "cursor", "--yes", "--url", d.url+"/mcp", "--token", made.Secret)
	d.saved("cursor", "a.md")
	if e, _ := d.drive.Stat(t.Context(), "a.md"); e.Actor.Label != "From the console" {
		t.Fatalf("%+v", e.Actor)
	}
	d.ok("connect", "gemini", "--yes", "--url", d.url, "--token", made.Secret)
	if r := d.ok("disconnect", "cursor", "--yes"); !strings.Contains(r.errOut, "The token you gave it still works") {
		t.Fatalf("%+v", r)
	}
	d.saved("gemini", "b.md")
}

func TestConnectLeavesNoTokenWhenItFails(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a folder that cannot be written")
	}
	d := newDesk(t)
	dir := filepath.Join(d.vars["HOME"], ".cursor")
	if err := os.Mkdir(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	d.fails("denied", "connect", "cursor", "--yes")
	if left := d.agents(); len(left) != 0 {
		t.Fatalf("%+v", left)
	}
	if _, err := os.Stat(filepath.Join(d.vars["BONITO_HOME"], "agents")); !os.IsNotExist(err) {
		t.Fatal("access was left behind", err)
	}
}

func TestDisconnectWhenTheServerIsAway(t *testing.T) {
	d := newDesk(t)
	d.ok("connect", "claude", "--yes")
	id := d.access("claude").TokenID
	d.vars["BONITO_TOKEN"] = "bon_other" // of something else, and no reason to stop
	d.saved("claude", "a.md")
	delete(d.vars, "BONITO_TOKEN")
	path := filepath.Join(d.vars["BONITO_HOME"], "config.json")
	data, _ := os.ReadFile(path)
	mustWrite(t, path, strings.ReplaceAll(string(data), d.url, "http://127.0.0.1:1"))
	d.fails("bonito token revoke "+id, "disconnect", "claude", "--yes")
	if d.access("claude").Server.Token != "" {
		t.Fatal("the secret is still on this computer")
	}
	if r := d.ok("connect", "--json"); strings.Contains(r.out, `"connected": true`) {
		t.Fatalf("%+v", r)
	}
	mustWrite(t, path, string(data))
	d.ok("disconnect", "claude", "--yes")
	if left := d.agents(); len(left) != 0 {
		t.Fatalf("%+v", left)
	}
	if _, err := os.Stat(filepath.Join(d.vars["BONITO_HOME"], "agents")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestConnectAgainKeepsTheLimits(t *testing.T) {
	d := newDesk(t)
	d.ok("connect", "claude", "--yes")
	d.saved("claude", "docs/a.md")
	d.ok("connect", "claude", "--yes", "--folder", "docs", "--read-only")
	if _, err := d.owner.RevokeToken(t.Context(), d.access("claude").TokenID); err != nil {
		t.Fatal(err)
	}
	d.ok("connect", "claude", "--yes")
	if g := d.agents()[0].Grants[0]; g.Folder != "docs" || g.Write {
		t.Fatalf("it got wider: %+v", g)
	}
	d.ok("connect", "claude", "--yes", "--drive", "team")
	if g := d.agents()[0].Grants[0]; g.Folder != "docs" || g.Write {
		t.Fatalf("it got wider: %+v", g)
	}
	d.ok("connect", "claude", "--yes", "--read-only=false")
	if g := d.agents()[0].Grants[0]; g.Folder != "docs" || !g.Write {
		t.Fatalf("%+v", g)
	}
	d.ok("connect", "claude", "--yes", "--folder", "/")
	if g := d.agents()[0].Grants[0]; g.Folder != "" || !g.Write {
		t.Fatalf("%+v", g)
	}
}

func TestDisconnectWithDamagedFiles(t *testing.T) {
	d := newDesk(t)
	before := files(t, d.vars["HOME"])
	d.ok("connect", "claude", "--yes")
	d.ok("connect", "claude", "--yes", "--name", "two")
	receipt := filepath.Join(d.vars["BONITO_HOME"], "connect", "claude.two.json")
	kept, _ := os.ReadFile(receipt)
	mustWrite(t, receipt, "{")
	d.ok("disconnect", "claude", "--yes")
	d.fails("damaged", "disconnect", "claude", "--yes", "--name", "two")
	mustWrite(t, receipt, string(kept))
	mustWrite(t, filepath.Join(d.vars["BONITO_HOME"], "agents", "claude.two.json"), "{")
	d.ok("connect")
	d.fails("bonito token list", "disconnect", "claude", "--yes", "--name", "two")
	after := files(t, d.vars["HOME"])
	if strings.Contains(after, "--agent") || strings.Contains(after, "agents") {
		t.Fatalf("left behind:\n%s\nbefore:\n%s", after, before)
	}
}

func TestCtrlCAtTheQuestion(t *testing.T) {
	d := newDesk(t)
	old := isTerminal
	t.Cleanup(func() { isTerminal = old })
	isTerminal = func(io.Reader) bool { return true }
	stdin, typed := io.Pipe()
	defer typed.Close()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	in := &cancelOnRead{Reader: stdin, cancel: stop}
	var out, errOut bytes.Buffer
	status := run(ctx, Env{Stdin: in, Stdout: &out, Stderr: &errOut, Getenv: d.getenv}, []string{"connect", "claude"})
	if status != ExitFailed || !strings.Contains(errOut.String(), "Go ahead? [y/N] ") ||
		!strings.Contains(errOut.String(), "Stopped. Nothing was changed.") || len(d.agents()) != 0 {
		t.Fatalf("%d %s", status, errOut.String())
	}
}

func TestAccessFollowsOnlyTheSameServer(t *testing.T) {
	c := &config.Config{Servers: []config.Server{
		{Name: "local", URL: "http://127.0.0.1:9", Token: "mine"},
		{Name: "team", URL: "https://new.example.com"},
		{Name: "own", URL: "https://10.0.0.9:7421", Fingerprint: "aa"},
	}}
	for _, tt := range []struct {
		had  config.Server // Token is that of the person
		want string
	}{
		{config.Server{Name: "other", URL: "http://127.0.0.1:7420", Token: "mine"}, "http://127.0.0.1:9"},
		{config.Server{Name: "local", URL: "http://127.0.0.1:7420", Token: "another"}, "http://127.0.0.1:7420"},
		{config.Server{Name: "local", URL: "https://old.example.com", Token: "mine"}, "https://old.example.com"},
		{config.Server{Name: "team", URL: "http://127.0.0.1:7420"}, "http://127.0.0.1:7420"},
		{config.Server{Name: "team", URL: "https://old.example.com"}, "https://old.example.com"},
		{config.Server{Name: "x", URL: "https://10.0.0.5:7421", Fingerprint: "AA"}, "https://10.0.0.9:7421"},
		{config.Server{Name: "own", URL: "https://10.0.0.5:7421", Fingerprint: "bb"}, "https://10.0.0.5:7421"},
	} {
		if got := (agentAccess{Server: tt.had, Owner: tokenSum(tt.had.Token)}).current(c).URL; got != tt.want {
			t.Errorf("%+v: got %s, want %s", tt.had, got, tt.want)
		}
	}
}

func TestConnectSandbox(t *testing.T) {
	d := newDesk(t)
	d.fails("only this computer can reach", "connect", "sandbox")
	d.fails("not encrypted", "connect", "sandbox", "--url", "http://drive.example.com")
	d.fails("--url looks like", "connect", "sandbox", "--url", "http://host.docker.internal/$(id)")
	d.fails("--folder is empty", "connect", "sandbox", "--folder=")
	if len(d.agents()) != 0 {
		t.Fatalf("%+v", d.agents())
	}
	if r := d.ok("connect", "sandbox", "--url", "http://host.docker.internal:7420/mcp"); !strings.Contains(r.out, "BONITO_URL='http://host.docker.internal:7420' ") {
		t.Fatalf("%+v", r)
	}
	if _, err := d.owner.RevokeToken(t.Context(), d.agents()[0].ID); err != nil {
		t.Fatal(err)
	}
	const at = "http://host.docker.internal:7420"
	r := d.ok("connect", "sandbox", "--url", at, "--read-only")
	made := d.agents()
	if len(made) != 1 || made[0].Kind != api.SandboxToken || made[0].Grants[0].Write || time.Until(*made[0].Expires) > sandboxTTL {
		t.Fatalf("%+v", made)
	}
	if !strings.Contains(r.out, "export BONITO_URL='"+at+"' BONITO_DRIVE='drv_") || strings.Contains(r.errOut, "bon_") || !strings.Contains(r.errOut, made[0].ID) {
		t.Fatalf("%+v", r)
	}
	var out sandboxAccess
	r = d.ok("connect", "sandbox", "--url", at, "--json", "--ttl", "5m")
	if err := json.Unmarshal([]byte(r.out), &out); err != nil || !strings.HasPrefix(out.Token, "bon_") || out.MCP != at+"/mcp?drive="+out.Drive || time.Until(out.Expires) > 5*time.Minute {
		t.Fatalf("%+v %v", out, err)
	}
	// The three variables are also what the bonito command takes.
	d.vars = map[string]string{"BONITO_URL": d.url, "BONITO_TOKEN": out.Token, "BONITO_DRIVE": out.Drive}
	if r := bonito(d.vars, "x", "put", "-", "from-sandbox.md"); r.status != 0 {
		t.Fatalf("%+v", r)
	}
}

// overTLS serves a server over TLS with its own certificate, as bonito serve
// --lan does, and returns the address and the fingerprint.
func overTLS(t *testing.T) (*desk, server.Place) {
	t.Helper()
	s, err := server.New(server.Config{Data: t.TempDir(), Name: "test", MCP: mcp.Handler})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	ready, done := make(chan string, 1), make(chan error, 1)
	go func() {
		done <- s.Serve(ctx, server.Listen{Local: "127.0.0.1:0", LAN: "127.0.0.1:0", Ready: func(url string) error { ready <- url; return nil }})
	}()
	t.Cleanup(func() { stop(); <-done })
	d := &desk{t: t}
	select {
	case d.url = <-ready:
	case err := <-done:
		t.Fatal(err)
	}
	made, err := s.Store.Setup(t.Context(), "Ada", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	d.vars = map[string]string{"BONITO_HOME": t.TempDir()}
	if d.owner, err = s.Account(made.Secret); err != nil {
		t.Fatal(err)
	}
	info, err := d.owner.CreateDrive(t.Context(), "team")
	if err != nil {
		t.Fatal(err)
	}
	if d.drive, err = d.owner.Open(t.Context(), info.ID); err != nil {
		t.Fatal(err)
	}
	if err := config.Update(d.getenv, func(c *config.Config) error {
		c.Set(config.Server{Name: "local", URL: d.url, Token: made.Secret})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Serve has not necessarily reached the point where it can share.
	var place server.Place
	for range 100 {
		if place, err = s.Share(t.Context(), true); err == nil {
			return d, place
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal(err)
	return nil, place
}

// paste runs a snippet and then more in a shell with nothing of this computer.
func paste(t *testing.T, snippet, more string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh")
	cmd.Stdin, cmd.Dir = strings.NewReader(snippet+more), t.TempDir()
	cmd.Env = []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestSandboxWithOwnCertificate(t *testing.T) {
	d, place := overTLS(t)
	_, other := overTLS(t)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(place.URL, "https://"))
	_, otherPort, _ := net.SplitHostPort(strings.TrimPrefix(other.URL, "https://"))

	d.fails("is not your server's", "connect", "sandbox", "--url", other.URL)
	if len(d.agents()) != 0 {
		t.Fatalf("%+v", d.agents())
	}

	// A name the certificate does not hold, as a container has for this computer.
	away := d.ok("connect", "sandbox", "--url", "https://drive.invalid:"+port).out
	connectTo := "--connect-to 'localhost:" + port + ":drive.invalid:" + port + "'"
	if !strings.Contains(away, "BONITO_URL='https://localhost:"+port+"'") || strings.Count(away, connectTo) != 2 {
		t.Fatalf("%s", away)
	}
	near := d.ok("connect", "sandbox", "--url", place.URL).out
	if strings.Contains(near, "--connect-to") || !strings.Contains(near, "BEGIN CERTIFICATE") || !strings.Contains(near, "--cacert") {
		t.Fatalf("%s", near)
	}
	var out sandboxAccess
	r := d.ok("connect", "sandbox", "--url", "https://drive.invalid:"+port, "--json")
	if err := json.Unmarshal([]byte(r.out), &out); err != nil || out.URL != "https://localhost:"+port ||
		out.ConnectTo != "localhost:"+port+":drive.invalid:"+port || !strings.Contains(out.Certificate, "BEGIN CERTIFICATE") {
		t.Fatalf("%+v %v", out, err)
	}

	if _, err := exec.LookPath("curl"); err != nil || runtime.GOOS == "windows" {
		t.Skip("needs sh and curl to run the snippet")
	}
	const calls = `printf 'TODO here\n' >f
bonito_drive -T f "$bonito_api/files/$n%20b.md" || exit 11
bonito_drive "$bonito_api/entries?recursive=true" || exit 12
bonito_drive "$bonito_api/files/$n%20b.md" || exit 13
bonito_drive "$bonito_api/grep" -H 'Content-Type: application/json' -d '{"pattern": "TODO"}' || exit 14
printf '%s\n' '{"jsonrpc":"2.0","method":"notifications/initialized"}' '{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"read","arguments":{"path":"NAME b.md"}}}' | sh "$HOME/.bonito/mcp.sh" || exit 15
`
	for name, snippet := range map[string]string{"near": near, "away": strings.ReplaceAll(away, "drive.invalid", "127.0.0.1")} {
		got, err := paste(t, snippet, "n="+name+"\n"+strings.ReplaceAll(calls, "NAME", name))
		for _, want := range []string{`"outcome":"applied"`, `"name":"` + name + ` b.md"`, "TODO here\n", `"matches":[{`, `"id":7,"result"`, "1\\tTODO here"} {
			if err != nil || !strings.Contains(got, want) {
				t.Fatalf("%s: no %q: %v\n%s", name, want, err, got)
			}
		}
	}
	led := strings.ReplaceAll(near, ":"+port, ":"+otherPort)
	for _, call := range []string{`bonito_drive "$bonito_api/entries"`, `echo '{}' | sh "$HOME/.bonito/mcp.sh"`} {
		if got, err := paste(t, led, call+"\n"); err == nil || !strings.Contains(got, "certificate") {
			t.Fatalf("another server was not refused: %v\n%s", err, got)
		}
	}

	// Signed in over the network, the pin is in the config.
	if err := config.Update(d.getenv, func(c *config.Config) error {
		c.Servers[0].URL, c.Servers[0].Fingerprint = place.URL, place.Fingerprint
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if r := d.ok("connect", "sandbox", "--url", "https://drive.invalid:"+port); !strings.Contains(r.out, "BEGIN CERTIFICATE") {
		t.Fatalf("%+v", r)
	}
}

func TestSandboxTokenStaysPrivate(t *testing.T) {
	real, err := exec.LookPath("curl")
	if err != nil || runtime.GOOS == "windows" {
		t.Skip("needs sh and curl to run the snippet")
	}
	d, place := overTLS(t)
	open := d.ok("connect", "sandbox", "--url", "http://host.docker.internal:7420").out
	for name, snippet := range map[string]string{
		"own certificate": d.ok("connect", "sandbox", "--url", place.URL).out,
		"plain":           strings.ReplaceAll(open, "http://host.docker.internal:7420", d.url),
	} {
		_, rest, _ := strings.Cut(snippet, "BONITO_TOKEN='")
		token, _, _ := strings.Cut(rest, "'")
		if !strings.HasPrefix(token, "bon_") {
			t.Fatalf("%s: %s", name, snippet)
		}
		if strings.Contains(snippet, "claude mcp add") && strings.Contains(snippet, `Bearer $BONITO_TOKEN`) {
			t.Errorf("%s: the token becomes an argument of claude: %s", name, snippet)
		}
		// Files left by an earlier snippet, which others can read.
		got, err := paste(t, `umask 022
mkdir -p "$HOME/.bonito" bin
for f in curl mcp.sh server.pem; do echo old >"$HOME/.bonito/$f"; done
printf '%s\n' '#!/bin/sh' 'printf "ARGS %s\n" "$*"' 'ps -o args= -p $$' 'exec `+real+` "$@"' >bin/curl
chmod +x bin/curl
PATH="$PWD/bin:$PATH"
`+snippet, `bonito_drive "$bonito_api/entries" || exit 11
[ ! -e "$HOME/.bonito/mcp.sh" ] || echo '{"jsonrpc":"2.0","id":7,"method":"ping"}' | sh "$HOME/.bonito/mcp.sh" || exit 12
echo "UMASK $(umask)"
cd "$HOME/.bonito" && ls -l
`)
		if err != nil || !strings.Contains(got, `"entries":[`) || !strings.Contains(got, "ARGS ") || !strings.Contains(got, "UMASK 0022") {
			t.Fatalf("%s: %v\n%s", name, err, got)
		}
		if strings.Contains(got, token) {
			t.Errorf("%s: the token is an argument of curl:\n%s", name, got)
		}
		private := 0
		for line := range strings.Lines(got) {
			if !strings.HasPrefix(line, "-") {
				continue
			}
			if private++; !strings.HasPrefix(line, "-rw-------") {
				t.Errorf("%s: others can read %s", name, line)
			}
		}
		if private == 0 || strings.Contains(snippet, "chmod") || strings.Index(snippet, "umask 077") > strings.Index(snippet, "cat >") {
			t.Errorf("%s: a file is not private from the start:\n%s", name, snippet)
		}
	}
}

func mustWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}
