//go:build unix

// Package e2e runs the real binary: one server and separate client machines.
package e2e

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/test/harness"
)

func TestMain(m *testing.M) {
	status := m.Run()
	harness.Cleanup()
	os.Exit(status)
}

func deadline(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func newHome(t *testing.T) *harness.Home {
	t.Helper()
	if testing.Short() {
		t.Skip("runs the real binary")
	}
	bin, err := harness.Build(deadline(t))
	if err != nil {
		t.Fatal(err)
	}
	h, err := harness.NewHome(bin)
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

// need skips a test whose commands this build does not have yet.
func need(t *testing.T, names ...string) {
	t.Helper()
	commands, err := harness.Commands(deadline(t), newHome(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if !commands[name] {
			t.Skipf("bonito has no %q command yet", name)
		}
	}
}

// run expects success.
func run(t *testing.T, h *harness.Home, stdin string, args []string) string {
	t.Helper()
	stdout, stderr, exit, err := h.RunInput(deadline(t), strings.NewReader(stdin), args...)
	if err != nil || exit != 0 {
		t.Fatalf("bonito %s: exit %d, %v\n%s%s", strings.Join(args, " "), exit, err, stdout, stderr)
	}
	return stdout
}

func serve(t *testing.T) *harness.Server {
	t.Helper()
	s, err := harness.Start(deadline(t), harness.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("server log:\n%s", s.Logs())
		}
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

// client is a machine signed in to the server and pointed at a drive.
func client(t *testing.T, s *harness.Server, token, drive string) *harness.Home {
	t.Helper()
	h := newHome(t)
	h.Setenv(harness.EnvURL, s.URL)
	h.Setenv(harness.EnvToken, token)
	h.Setenv(harness.EnvDrive, drive)
	return h
}

func TestVersionAndHelp(t *testing.T) {
	h := newHome(t)
	if got := run(t, h, "", harness.VersionArgs()); !strings.HasPrefix(got, "bonito ") {
		t.Fatalf("version printed %q", got)
	}
	got := run(t, h, "", harness.HelpArgs())
	if !harness.ParseCommands(got)["version"] {
		t.Fatalf("help does not list the version command:\n%s", got)
	}
}

func TestUnknownCommand(t *testing.T) {
	stdout, stderr, exit, err := newHome(t).Run(deadline(t), "frobnicate")
	if err != nil || exit != 2 || stdout != "" || !strings.Contains(stderr, "bonito help") {
		t.Fatalf("exit %d, %v, stdout %q, stderr %q", exit, err, stdout, stderr)
	}
}

func TestServeGivesAFirstToken(t *testing.T) {
	need(t, "serve")
	s := serve(t)
	if s.Token == "" {
		t.Fatalf("no token:\n%s", s.Logs())
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if left, err := harness.Strays(s.Data); err != nil || len(left) > 0 {
		t.Fatalf("left after Stop: %v, %v", left, err)
	}
}

func TestSecondClientReadsWhatTheFirstWrote(t *testing.T) {
	need(t, "serve", "drive create", "put", "cat")
	s := serve(t)
	run(t, client(t, s, s.Token, ""), "", harness.CreateDriveArgs("team"))
	a, b := client(t, s, s.Token, "team"), client(t, s, s.Token, "team")
	const text = "written on one machine\n"
	run(t, a, text, harness.PutArgs("notes/hello.md"))
	if got := run(t, b, "", harness.CatArgs("notes/hello.md")); got != text {
		t.Fatalf("the second client read %q", got)
	}
}

func TestAcknowledgedWriteSurvivesKill(t *testing.T) {
	need(t, "serve", "drive create", "put", "cat")
	s := serve(t)
	run(t, client(t, s, s.Token, ""), "", harness.CreateDriveArgs("team"))
	a := client(t, s, s.Token, "team")
	// One inline write and one that goes through blocks.
	files := map[string]string{"small.txt": "small\n", "big.txt": strings.Repeat("0123456789abcdef\n", 100_000)}
	for path, text := range files {
		run(t, a, text, harness.PutArgs(path))
	}
	if err := s.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := s.Restart(deadline(t)); err != nil {
		t.Fatal(err)
	}
	b := client(t, s, s.Token, "team")
	for path, text := range files {
		if got := run(t, b, "", harness.CatArgs(path)); got != text {
			t.Fatalf("%s after kill -9: %d bytes, want %d", path, len(got), len(text))
		}
	}
}

func TestWrongTokenSaysWhatToDo(t *testing.T) {
	need(t, "serve", "cat")
	s := serve(t)
	const wrong = "bon_notARealTokenAtAll000000000000"
	stdout, stderr, exit, err := client(t, s, wrong, "team").Run(deadline(t), harness.CatArgs("a.txt")...)
	if err != nil || exit == 0 {
		t.Fatalf("exit %d, %v: %s%s", exit, err, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, wrong) {
		t.Fatalf("the message repeats the token: %s", stderr)
	}
	said := strings.ToLower(stderr)
	if !strings.Contains(said, "token") && !strings.Contains(said, "sign") && !strings.Contains(said, "log in") {
		t.Fatalf("the message does not say the access was refused: %q", stderr)
	}
	for _, step := range []string{"bonito login", "bonito join", "bonito token", "sign in", "log in", "bonito_token", "ask ", "make a new", "create a new"} {
		if strings.Contains(said, step) {
			return
		}
	}
	t.Fatalf("the message does not say what to do next: %q", stderr)
}
