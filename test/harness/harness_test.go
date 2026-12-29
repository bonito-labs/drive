//go:build unix

package harness

import (
	"context"
	"flag"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The harness is tested with a shell standing in for bonito, so these tests run
// without a build. Each shell leaves a grandchild behind.
func shellHome(t *testing.T) *Home {
	t.Helper()
	h, err := NewHome("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := h.Cleanup(); err != nil {
			t.Error(err)
		}
	})
	return h
}

// A second copy of this test binary is the long-running process: macOS hides
// the environment of system binaries, which is how strays are found, so sleep
// would not do.
func TestMain(m *testing.M) {
	if os.Getenv("HARNESS_NAP") != "" && len(os.Args) == 1 {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	if mode := os.Getenv("HARNESS_SERVER"); mode != "" && len(os.Args) > 1 && os.Args[1] == "serve" {
		fakeServer(mode, os.Args[2:])
	}
	os.Exit(m.Run())
}

// fakeServer stands in for bonito serve, so that Server is tested without one.
func fakeServer(mode string, args []string) {
	flags := flag.NewFlagSet("serve", flag.ExitOnError)
	data, listen := flags.String("data", "", ""), flags.String("listen", "", "")
	flags.Parse(args)
	switch mode {
	case "exit":
		os.Stderr.WriteString("cannot open the data folder\n")
		os.Exit(1)
	case "hang":
		os.Stderr.WriteString("starting slowly\n")
		time.Sleep(time.Minute)
	}
	if _, err := os.Stat(*data); err != nil {
		os.MkdirAll(*data, 0o700)
		saved := `{"servers":[{"name":"local","url":"http://` + *listen + `","token":"bon_0123456789abcdef"}]}`
		os.WriteFile(filepath.Join(os.Getenv(EnvHome), "config.json"), []byte(saved), 0o600)
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	go func() {
		<-stop
		os.Stderr.WriteString("stopped cleanly\n")
		os.Exit(0)
	}()
	os.Stderr.WriteString(http.ListenAndServe(*listen, http.NotFoundHandler()).Error())
	os.Exit(1)
}

func fake(t *testing.T, mode string) Options {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Options{Bin: self, Env: []string{"HARNESS_SERVER=" + mode}}
}

func TestServerLifecycle(t *testing.T) {
	s, err := Start(t.Context(), fake(t, "ok"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	if s.Token != "bon_0123456789abcdef" {
		t.Fatalf("token %q from:\n%s", s.Token, s.Logs())
	}
	url, first := s.URL, s.PID()
	answers := func() bool {
		r, err := http.Get(url + ProbePath)
		if err == nil {
			r.Body.Close()
		}
		return err == nil
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if answers() || alive(first) || !strings.Contains(s.Logs(), "stopped cleanly") {
		t.Fatalf("after Stop:\n%s", s.Logs())
	}
	if err := s.Restart(t.Context()); err != nil {
		t.Fatal(err)
	}
	second := s.PID()
	if !answers() || second == first {
		t.Fatal("Restart did not bring it back on the same address")
	}
	if err := s.Kill(); err != nil {
		t.Fatal(err)
	}
	gone(t, second)
	if answers() || strings.Count(s.Logs(), "stopped cleanly") != 1 {
		t.Fatalf("Kill was not abrupt:\n%s", s.Logs())
	}
	if err := s.Restart(t.Context()); err != nil || !answers() {
		t.Fatalf("Restart after Kill: %v", err)
	}
}

func TestServerThatFails(t *testing.T) {
	for mode, want := range map[string]string{"exit": "cannot open the data folder", "hang": "starting slowly"} {
		opt := fake(t, mode)
		opt.Ready = 2 * time.Second
		s, err := Start(t.Context(), opt)
		if err == nil {
			s.Close()
			t.Fatalf("%s: started", mode)
		}
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: the error has no log tail: %v", mode, err)
		}
		if left, err := Strays("serve"); err != nil || len(left) > 0 {
			t.Errorf("%s: left %v, %v", mode, left, err)
		}
	}
}

func family(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	nap := "HARNESS_NAP=1 '" + strings.ReplaceAll(self, "'", `'\''`) + "'"
	return nap + " & echo $!; " + nap
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func gone(t *testing.T, pids ...int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if !slices.ContainsFunc(pids, alive) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("processes of %v are still running", pids)
		}
	}
}

func grandchild(t *testing.T, p *Proc) int {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if line, _, ok := strings.Cut(p.Stdout(), "\n"); ok {
			pid, err := strconv.Atoi(line)
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
		if time.Now().After(deadline) {
			t.Fatalf("no grandchild: %s", p.Stderr())
		}
	}
}

func TestKillLeavesNoProcess(t *testing.T) {
	h := shellHome(t)
	p, err := h.Start("-c", family(t))
	if err != nil {
		t.Fatal(err)
	}
	child := grandchild(t, p)
	if !alive(p.PID()) || !alive(child) {
		t.Fatal("the processes are not running before Kill")
	}
	if err := p.Kill(); err != nil {
		t.Fatal(err)
	}
	gone(t, p.PID(), child)
}

func TestCleanupLeavesNoProcess(t *testing.T) {
	h := shellHome(t)
	// set -m puts the grandchild in its own process group, as a daemon would
	// be, so that only the search for strays can find it.
	p, err := h.Start("-c", "set -m; "+family(t))
	if err != nil {
		t.Fatal(err)
	}
	child := grandchild(t, p)
	strays, err := Strays(h.Dir)
	if err != nil || !slices.Contains(strays, child) {
		t.Fatalf("Strays did not see %d: %v, %v", child, strays, err)
	}
	if err := h.Cleanup(); err != nil {
		t.Fatal(err)
	}
	gone(t, p.PID(), child)
	if _, err := os.Stat(h.Dir); !os.IsNotExist(err) {
		t.Fatalf("the home is still there: %v", err)
	}
}

func TestRunReportsExitAndKeepsTheRealHomeOut(t *testing.T) {
	t.Setenv(EnvToken, "bon_from_the_caller")
	h := shellHome(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stdout, stderr, exit, err := h.Run(ctx, "-c", `echo "$HOME|$BONITO_HOME|$BONITO_TOKEN"; echo no >&2; exit 3`)
	if err != nil || exit != 3 || stderr != "no\n" || stdout != h.Dir+"|"+h.Bonito+"|\n" {
		t.Fatalf("Run = %q, %q, %d, %v", stdout, stderr, exit, err)
	}
	short, done := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer done()
	if _, _, _, err := h.Run(short, "-c", "exec sleep 60"); err == nil {
		t.Fatal("Run outlived its context")
	}
}

func TestMountsAreSeen(t *testing.T) {
	// The root is always mounted, so it proves the table is read.
	points, err := mountsUnder("/")
	if err != nil || !slices.Contains(points, "/") {
		t.Fatalf("mountsUnder(/) = %v, %v", points, err)
	}
}

func TestParseCommands(t *testing.T) {
	got := ParseCommands("Bonito\n\nCommands:\n  serve              Run\n  token create       Make\n  averyveryverylongcommand Do\n\nRun x.\n  not                this\n")
	for _, name := range []string{"serve", "token create", "averyveryverylongcommand"} {
		if !got[name] {
			t.Errorf("missing %q in %v", name, got)
		}
	}
	if len(got) != 3 {
		t.Errorf("got %v", got)
	}
}

// TestParentDeath kills a whole test process and checks that the watchdog takes
// its children, grandchildren and temp folders with it.
func TestParentDeath(t *testing.T) {
	if os.Getenv("HARNESS_VICTIM") != "" {
		h, err := NewHome("/bin/sh")
		if err != nil {
			t.Fatal(err)
		}
		p, err := h.Start("-c", family(t))
		if err != nil {
			t.Fatal(err)
		}
		child := grandchild(t, p)
		os.Stdout.WriteString("victim " + strconv.Itoa(p.PID()) + " " + strconv.Itoa(child) + " " + h.Dir + "\n")
		time.Sleep(30 * time.Second)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestParentDeath$")
	cmd.Env = append(os.Environ(), "HARNESS_VICTIM=1")
	out := &output{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	var fields []string
	for deadline := time.Now().Add(10 * time.Second); fields == nil; time.Sleep(10 * time.Millisecond) {
		if _, rest, ok := strings.Cut(out.String(), "victim "); ok && strings.HasSuffix(rest, "\n") {
			fields = strings.SplitN(strings.TrimSpace(rest), " ", 3)
		} else if time.Now().After(deadline) {
			t.Fatalf("the victim did not report: %s", out)
		}
	}
	first, _ := strconv.Atoi(fields[0])
	second, _ := strconv.Atoi(fields[1])
	if !alive(first) || !alive(second) {
		t.Fatal("the victim's processes are not running")
	}
	cmd.Process.Kill()
	cmd.Wait()
	gone(t, first, second)
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(fields[2]); os.IsNotExist(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the victim's home %s is still there", fields[2])
		}
	}
}
