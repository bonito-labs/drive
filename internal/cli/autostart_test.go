package cli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The login job runs this test binary.
func init() {
	if len(os.Args) > 1 && os.Args[1] == atLoginName {
		localAddress, lanAddress = "127.0.0.1:0", "127.0.0.1:0"
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		os.Exit(Main(ctx, os.Args[1:]))
	}
	// No test may reach the launchctl or systemctl of the person by accident.
	runTool = func(context.Context, string, ...string) ([]byte, error) {
		return nil, errors.New("no launchctl or systemctl in tests")
	}
}

// fakeTools answers as launchctl, systemctl and loginctl would.
type fakeTools struct {
	calls  []string
	loaded bool
	no     map[string]bool
}

func (f *fakeTools) run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	for prefix := range f.no {
		if strings.HasPrefix(call, prefix) {
			return []byte("refused"), errors.New("exit status 1")
		}
	}
	switch {
	case name == "launchctl" && args[0] == "print" && !f.loaded:
		return nil, errors.New("exit status 113")
	case name == "launchctl" && args[0] == "bootstrap":
		f.loaded = true
	case name == "launchctl" && args[0] == "bootout":
		f.loaded = false
	case name == "loginctl":
		return []byte("Linger=no\n"), nil
	}
	return nil, nil
}

func useFake(t *testing.T) *fakeTools {
	t.Helper()
	f := &fakeTools{no: map[string]bool{}}
	old := runTool
	runTool = f.run
	t.Cleanup(func() { runTool = old })
	return f
}

const oddPath = `/home/Zoë & Co/a "b" 'c' 100% $HOME <d>\e/bonito ü 漢`

var oddJob = jobSpec{
	Program: oddPath,
	Log:     "/tmp/log 100%/server.log",
	Env:     [][2]string{{"HOME", `/home/a b & c`}, {"BONITO_HOME", `/x/%h $y "z" \`}},
}

func TestLaunchdPlist(t *testing.T) {
	l := &launchd{name: "dev.bonito.drive", home: "/home/a", uid: 501}
	got := string(l.plist(oddJob))
	want := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>dev.bonito.drive</string>
	<key>ProgramArguments</key>
	<array>
		<string>/home/Zoë &amp; Co/a &#34;b&#34; &#39;c&#39; 100% $HOME &lt;d&gt;\e/bonito ü 漢</string>
		<string>start-at-login</string>
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>HOME</key>
		<string>/home/a b &amp; c</string>
		<key>BONITO_HOME</key>
		<string>/x/%h $y &#34;z&#34; \</string>
	</dict>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>StandardOutPath</key>
	<string>/tmp/log 100%/server.log</string>
	<key>StandardErrorPath</key>
	<string>/tmp/log 100%/server.log</string>
</dict>
</plist>
`
	if got != want {
		t.Errorf("got:\n%s", got)
	}
	var parsed struct {
		Strings []string `xml:"dict>array>string"`
	}
	if err := xml.Unmarshal([]byte(got), &parsed); err != nil || len(parsed.Strings) != 2 || parsed.Strings[0] != oddPath {
		t.Errorf("read back: %q %v", parsed.Strings, err)
	}
	// macOS reads it the same way.
	if runtime.GOOS == "darwin" {
		cmd := exec.Command("plutil", "-extract", "ProgramArguments.0", "raw", "-o", "-", "-")
		cmd.Stdin = strings.NewReader(got)
		if out, err := cmd.Output(); err != nil || strings.TrimSuffix(string(out), "\n") != oddPath {
			t.Errorf("plutil: %q %v", out, err)
		}
	}
}

func TestSystemdUnit(t *testing.T) {
	got := string((&systemd{name: "bonito-drive"}).unit(oddJob))
	want := `# Written by bonito. bonito up --no-login removes it.
[Unit]
Description=Bonito Drive at login
StartLimitIntervalSec=0

[Service]
Type=simple
ExecStart=/bin/sh -c "exec \"$$0\" \"$$@\"" "/home/Zoë & Co/a \"b\" 'c' 100%% $$HOME <d>\\e/bonito ü 漢" start-at-login
Environment="HOME=/home/a b & c"
Environment="BONITO_HOME=/x/%%h $y \"z\" \\"
StandardOutput=append:/tmp/log 100%%/server.log
StandardError=append:/tmp/log 100%%/server.log
Restart=on-failure
RestartSec=5
KillMode=process
TimeoutStopSec=60

[Install]
WantedBy=default.target
`
	if got != want {
		t.Errorf("got:\n%s", got)
	}
	plain := string((&systemd{name: "bonito-drive"}).unit(jobSpec{Program: "/opt/my tools/bonito", Log: "/l"}))
	if !strings.Contains(plain, "\nExecStart=\"/opt/my tools/bonito\" start-at-login\n") {
		t.Errorf("got:\n%s", plain)
	}
}

func TestJobRefusesLineBreaks(t *testing.T) {
	f := useFake(t)
	j := jobSpec{Program: "/a\nExecStartPre=/bin/x", Log: "/l"}
	for _, s := range []starter{&launchd{name: "n", home: t.TempDir()}, &systemd{name: "n", folder: t.TempDir()}} {
		if err := s.install(t.Context(), j); err == nil {
			t.Errorf("%T installed it", s)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("ran %q", f.calls)
	}
}

func TestLaunchdCalls(t *testing.T) {
	f := useFake(t)
	l := &launchd{name: "n", home: t.TempDir(), uid: 7}
	for range 2 {
		if err := l.install(t.Context(), oddJob); err != nil {
			t.Fatal(err)
		}
	}
	other := oddJob
	other.Program = "/moved/bonito"
	if err := l.install(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	if err := l.remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(l.file()); !os.IsNotExist(err) || f.loaded {
		t.Errorf("left: %v %v", err, f.loaded)
	}
	want := []string{
		"launchctl print gui/7/n", "launchctl bootstrap gui/7 " + l.file(),
		"launchctl print gui/7/n", "launchctl kickstart gui/7/n",
		"launchctl print gui/7/n", "launchctl bootout gui/7/n", "launchctl print gui/7/n", "launchctl bootstrap gui/7 " + l.file(),
		"launchctl print gui/7/n", "launchctl bootout gui/7/n", "launchctl print gui/7/n",
	}
	if !slices.Equal(f.calls, want) {
		t.Errorf("%q", f.calls)
	}
}

func TestSystemdCalls(t *testing.T) {
	f := useFake(t)
	s := &systemd{name: "n", folder: t.TempDir(), uid: 7}
	if note := s.note(t.Context()); !strings.Contains(note, "enable-linger") {
		t.Errorf("%q", note)
	}
	for range 2 {
		if err := s.install(t.Context(), oddJob); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.remove(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"loginctl show-user 7 --property=Linger",
		"systemctl --user daemon-reload", "systemctl --user enable n.service", "systemctl --user start n.service",
		"systemctl --user enable n.service", "systemctl --user start n.service",
		"systemctl --user disable n.service", "systemctl --user daemon-reload",
	}
	if !slices.Equal(f.calls, want) {
		t.Errorf("%q", f.calls)
	}
	f.no["systemctl --user show-environment"] = true
	if err := s.usable(t.Context()); err == nil || !strings.Contains(err.Error(), "no systemd") {
		t.Errorf("%v", err)
	}
}

func atTerminal(t *testing.T) {
	t.Helper()
	old := isTerminal
	isTerminal = func(io.Reader) bool { return true }
	t.Cleanup(func() { isTerminal = old })
}

func loginComputer(t *testing.T) (computer, *fakeTools) {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" || os.Geteuid() == 0 {
		t.Skip("starting at login is for a person on macOS or Linux")
	}
	return newComputer(t), useFake(t)
}

func TestUpAsksOnce(t *testing.T) {
	c, f := loginComputer(t)
	home := c["BONITO_HOME"]
	if r := c.ok(t, "up", "--json"); strings.Contains(r.errOut, "log in") || readAutostart(home).Start != nil {
		t.Fatalf("asked a script: %+v", r)
	}
	if r := c.ok(t, "up"); strings.Contains(r.errOut, "log in?") || len(f.calls) != 0 {
		t.Fatalf("asked without a terminal: %+v %q", r, f.calls)
	}
	atTerminal(t)
	if r := c.ok(t, "up", "--json"); strings.Contains(r.errOut, "log in?") {
		t.Fatalf("asked with --json: %+v", r)
	}
	// No answer at all is not a yes.
	if r := c.ok(t, "up"); !strings.Contains(r.errOut, "log in? [Y/n]") || readAutostart(home).Start != nil {
		t.Fatalf("end of input: %+v", r)
	}
	r := bonito(c, "n\n", "up")
	if s := readAutostart(home); r.status != 0 || s.Start == nil || *s.Start {
		t.Fatalf("no: %+v %+v", r, s)
	}
	if r = bonito(c, "y\n", "up"); strings.Contains(r.errOut, "log in?") || readAutostart(home).on() {
		t.Fatalf("asked twice: %+v", r)
	}
	if got := c.ok(t, "status").out; !strings.Contains(got, "At login: does not start. To change that: bonito up --login") {
		t.Errorf("%s", got)
	}

	r = c.ok(t, "up", "--login")
	jobs, err := newStarter(Env{Getenv: func(k string) string { return c[k] }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(jobs.file()); err != nil || !strings.HasPrefix(jobs.file(), c["HOME"]) || !strings.Contains(r.out, "starts when you log in") {
		t.Fatalf("--login: %v %s %+v", err, jobs.file(), r)
	}
	if got := c.ok(t, "status").out; !strings.Contains(got, "At login: Bonito starts by itself.") {
		t.Errorf("%s", got)
	}
	var up upResult
	if err := json.Unmarshal([]byte(c.ok(t, "up", "--json").out), &up); err != nil || !up.AtLogin {
		t.Errorf("%+v %v", up, err)
	}
	if got := c.ok(t, "down").out; !strings.Contains(got, "starts again at your next login; to turn that off: bonito down --no-login") || !readAutostart(home).Down {
		t.Errorf("down: %s", got)
	}
	c.ok(t, "up")
	if readAutostart(home).Down {
		t.Error("up left the server marked as stopped")
	}
	c.ok(t, "up", "--no-login")
	if _, err := os.Stat(jobs.file()); !os.IsNotExist(err) || readAutostart(home).on() {
		t.Errorf("--no-login left the job: %v", err)
	}
	if got := c.ok(t, "down").out; got != "Stopped the server. Start it again with bonito up.\n" {
		t.Errorf("down: %q", got)
	}
	if r := c.run("up", "--login", "--no-login"); r.status != ExitUsage {
		t.Errorf("%+v", r)
	}
}

func TestUpYesAndRepair(t *testing.T) {
	c, f := loginComputer(t)
	home := c["BONITO_HOME"]
	atTerminal(t)
	if r := bonito(c, "\n", "up"); r.status != 0 || !readAutostart(home).on() {
		t.Fatalf("enter means yes: %+v %q", r, f.calls)
	}
	exe, _ := os.Executable()
	if got := readAutostart(home).Program; !sameProgram(got, exe) {
		t.Fatalf("program %q, not %q", got, exe)
	}
	if err := changeAutostart(home, func(s *autostart) { s.Program = "/gone/bonito" }); err != nil {
		t.Fatal(err)
	}
	if got := c.ok(t, "status").out; !strings.Contains(got, "not all of it is there") {
		t.Errorf("%s", got)
	}
	c.ok(t, "up", "--json")
	if got := readAutostart(home).Program; !sameProgram(got, exe) {
		t.Errorf("not repaired: %q", got)
	}
}

func TestLoginThatFailsIsNotRemembered(t *testing.T) {
	c, f := loginComputer(t)
	f.no["launchctl bootstrap"], f.no["systemctl --user show-environment"] = true, true
	r := c.run("up", "--login")
	if r.status == 0 || readAutostart(c["BONITO_HOME"]).Start != nil {
		t.Fatalf("%+v", r)
	}
	atTerminal(t)
	f.no = map[string]bool{"systemctl --user show-environment": true}
	if runtime.GOOS == "linux" {
		if r := c.ok(t, "up"); strings.Contains(r.errOut, "log in?") {
			t.Errorf("asked without systemd: %+v", r)
		}
	}
}

func TestProgramPathKeepsTheStableLink(t *testing.T) {
	prefix := t.TempDir()
	real := filepath.Join(prefix, "Cellar", "bonito", "1.0", "bin", "bonito")
	stable := filepath.Join(prefix, "bin", "bonito")
	for _, dir := range []string{filepath.Dir(real), filepath.Dir(stable)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(real, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../Cellar/bonito/1.0/bin/bonito", stable); err != nil {
		t.Skip(err)
	}
	old := executable
	executable = func() (string, error) { return real, nil }
	t.Cleanup(func() { executable = old })
	got, err := programPath()
	want, _ := filepath.EvalSymlinks(prefix)
	if err != nil || got != filepath.Join(want, "bin", "bonito") {
		t.Errorf("%q %v", got, err)
	}
}

func TestUnmountForgetsForLogin(t *testing.T) {
	c := newComputer(t)
	state := filepath.Join(c["BONITO_HOME"], mountsFolder, "d1")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	r := mountRecord{Server: "s", Drive: "Drive", DriveID: "d1", Folder: filepath.Join(c["HOME"], "Drive"), state: state}
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"Drive"}, {r.Folder}, {"--all"}} {
		keepMount(state)
		c.ok(t, append([]string{"unmount"}, args...)...)
		if keptMount(state) {
			t.Errorf("unmount %q keeps it for the next login", args)
		}
	}
	keepMount(state)
	c.run("unmount", "--keep", "Drive")
	if !keptMount(state) {
		t.Error("--keep forgot it")
	}
}

func kill(pid int) {
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}

// TestRealLaunchd installs a job with a throwaway label in this person's
// launchd and takes it away again.
func TestRealLaunchd(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("BONITO_TEST_LAUNCHD") != "1" {
		t.Skip("set BONITO_TEST_LAUNCHD=1 on macOS")
	}
	letters := strings.ToLower(rand.Text()[:10])
	oldName, oldTool := launchdName, runTool
	launchdName = "dev.bonito.test." + letters
	runTool = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name != "launchctl" || !strings.Contains(strings.Join(args, " "), launchdName) {
			return nil, errors.New("refused: not the throwaway job")
		}
		return exec.CommandContext(ctx, name, args...).CombinedOutput()
	}
	t.Cleanup(func() { launchdName, runTool = oldName, oldTool })

	c := newComputer(t)
	t.Setenv("BONITO_NOBROWSE", "1")
	env := Env{Getenv: func(k string) string { return c[k] }}
	jobs, err := newStarter(env)
	if err != nil {
		t.Fatal(err)
	}
	l := jobs.(*launchd)
	if !strings.HasPrefix(l.name, "dev.bonito.test.") {
		t.Fatalf("label %s", l.name)
	}
	// Runs before the cleanup of the computer, also when the test fails.
	t.Cleanup(func() {
		exec.Command("launchctl", "bootout", l.target()).Run()
		os.Remove(l.file())
		if t.Failed() {
			log, _ := os.ReadFile(filepath.Join(c["BONITO_HOME"], "server", logFile))
			t.Logf("server.log:\n%s", log)
		}
	})

	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := free.Addr().String()
	free.Close()
	dir := filepath.Join(c["BONITO_HOME"], "server")
	await := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(40 * time.Second); !ok(); time.Sleep(100 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("gave up waiting until %s", what)
			}
		}
	}
	server := func() (runInfo, bool) { return running(context.Background(), dir) }
	jobPID := func() int {
		out, _ := exec.Command("launchctl", "print", l.target()).CombinedOutput()
		for line := range strings.Lines(string(out)) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "pid = "); ok {
				n, _ := strconv.Atoi(v)
				return n
			}
		}
		return 0
	}

	// The job by itself starts the server, as after a restart of the computer.
	c.ok(t, "up", "--listen", address)
	c.ok(t, "down")
	c.ok(t, "up", "--login", "--listen", address)
	await("the job runs", func() bool { return jobPID() != 0 })
	c.ok(t, "down")
	if out, err := exec.Command("launchctl", "kickstart", "-k", l.target()).CombinedOutput(); err != nil {
		t.Fatalf("kickstart: %s %v", out, err)
	}
	var first runInfo
	await("the job has started the server", func() (ok bool) { first, ok = server(); return ok })
	if first.URL != "http://"+address {
		t.Errorf("came back at %s, not %s", first.URL, address)
	}
	t.Logf("job %s (pid %d) started server pid %d", l.name, jobPID(), first.PID)

	kill(first.PID)
	var second runInfo
	await("the server is back after kill -9", func() (ok bool) { second, ok = server(); return ok && second.PID != first.PID })
	t.Logf("after kill -9 of %d the server is %d", first.PID, second.PID)

	// The watcher itself crashes: launchd starts it again and the server stays.
	watcher := jobPID()
	kill(watcher)
	await("launchd has restarted the job", func() bool { p := jobPID(); return p != 0 && p != watcher })
	time.Sleep(time.Second)
	if now, ok := server(); !ok || now.PID != second.PID {
		t.Errorf("the server did not survive its watcher: %+v %v", now, ok)
	}

	c.ok(t, "down")
	time.Sleep(4 * time.Second)
	if run, ok := server(); ok {
		t.Fatalf("down did not keep it down: %+v", run)
	}
	t.Log("down kept it down for 4 s with the job loaded")

	c.ok(t, "up")
	third, ok := server()
	if !ok {
		t.Fatal("up did not start it")
	}
	c.ok(t, "up", "--no-login")
	if _, err := os.Stat(l.file()); !os.IsNotExist(err) {
		t.Errorf("the plist is still there: %v", err)
	}
	if out, err := exec.Command("launchctl", "print", l.target()).CombinedOutput(); err == nil {
		t.Errorf("the job is still loaded:\n%s", out)
	}
	if now, ok := server(); !ok || now.PID != third.PID {
		t.Errorf("taking the job away stopped the server: %+v %v", now, ok)
	}
	kill(third.PID)
	time.Sleep(3 * time.Second)
	if _, ok := server(); ok {
		t.Error("something still restarts the server")
	}
	t.Log("--no-login left no plist, no job and nothing that restarts")
}
