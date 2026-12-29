//go:build unix

// Package gate measures lines of the 1.0 gate with real processes. Each test
// is run by its script in scripts/gate and leaves one result line in the file
// that BONITO_GATE_RESULT names.
package gate

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/test/harness"
)

var resultFile = os.Getenv("BONITO_GATE_RESULT")

func TestMain(m *testing.M) {
	code := m.Run()
	harness.Cleanup()
	os.Exit(code)
}

// gate is one line being measured.
type gate struct {
	*testing.T
	ctx      context.Context
	bin      string
	measured []string
	failed   []string
	unproven []string
}

func start(t *testing.T) *gate {
	if resultFile == "" {
		t.Skip("run through scripts/gate.sh")
	}
	deadline, ok := t.Deadline()
	if !ok {
		deadline = time.Now().Add(time.Hour)
	}
	// Cleanup needs time before go test gives up.
	ctx, cancel := context.WithDeadline(context.Background(), deadline.Add(-time.Minute))
	t.Cleanup(cancel)
	bin, err := harness.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}
	g := &gate{T: t, ctx: ctx, bin: bin}
	// Registered first, so it runs after everything else has been cleaned up.
	t.Cleanup(g.write)
	return g
}

func (g *gate) note(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	g.Log(line)
	g.measured = append(g.measured, line)
}

// broken records why the line fails.
func (g *gate) broken(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	g.Log("FAILS THE LINE: " + line)
	g.failed = append(g.failed, line)
}

// open records what keeps the line from being proven.
func (g *gate) open(format string, args ...any) {
	g.unproven = append(g.unproven, fmt.Sprintf(format, args...))
}

func (g *gate) write() {
	status, parts := "pass", g.measured
	switch {
	case len(g.failed) > 0:
		status, parts = "fail", append(slices.Clone(g.failed), parts...)
	case g.T.Failed() || g.T.Skipped():
		status, parts = "fail", append([]string{"the check did not finish"}, parts...)
	case len(g.unproven) > 0:
		status, parts = "skip", append(parts, g.unproven...)
	}
	line := strings.NewReplacer("\t", " ", "\n", " ", "|", "/").Replace(strings.Join(parts, "; "))
	if err := os.WriteFile(resultFile, []byte(status+"\t"+line+"\n"), 0o644); err != nil {
		g.Error(err)
	}
}

func (g *gate) must(err error) {
	g.Helper()
	if err != nil {
		g.Fatal(err)
	}
}

func (g *gate) server(opt harness.Options) *harness.Server {
	g.Helper()
	opt.Bin = g.bin
	s, err := harness.Start(g.ctx, opt)
	g.must(err)
	g.Cleanup(func() {
		if err := s.Close(); err != nil {
			g.Error(err)
		}
	})
	return s
}

// home is a new machine. Its mounts are gone before anything that was made
// earlier, such as the server, is closed.
func (g *gate) home() *harness.Home {
	g.Helper()
	h, err := harness.NewHome(g.bin)
	g.must(err)
	g.Cleanup(func() {
		if err := h.Cleanup(); err != nil {
			g.Error(err)
		}
	})
	return h
}

// signedIn is a new machine that uses drive on the server at url.
func (g *gate) signedIn(url, token, drive string) *harness.Home {
	g.Helper()
	h := g.home()
	h.Setenv(harness.EnvURL, url)
	h.Setenv(harness.EnvToken, token)
	h.Setenv(harness.EnvDrive, drive)
	return h
}

// run runs bonito and returns what it printed; a failure ends the test.
func (g *gate) run(h *harness.Home, args ...string) string {
	g.Helper()
	ctx, cancel := context.WithTimeout(g.ctx, 3*time.Minute)
	defer cancel()
	stdout, stderr, exit, err := h.Run(ctx, args...)
	g.must(err)
	if exit != 0 {
		g.Fatalf("bonito %s: exit %d: %s%s", strings.Join(args, " "), exit, stdout, stderr)
	}
	return stdout
}

func (g *gate) mount(h *harness.Home, drive string) string {
	g.Helper()
	dir := filepath.Join(h.Dir, "mnt")
	g.must(h.Mount(g.ctx, drive, dir))
	return dir
}

// install puts the binary where install.sh would and into PATH.
func (g *gate) install(h *harness.Home) {
	g.Helper()
	dir := filepath.Join(h.Dir, ".local", "bin")
	g.must(os.MkdirAll(dir, 0o755))
	data, err := os.ReadFile(g.bin)
	g.must(err)
	h.Bin = filepath.Join(dir, "bonito")
	g.must(os.WriteFile(h.Bin, data, 0o755))
	h.Setenv("PATH", dir+":/usr/bin:/bin:/usr/sbin:/sbin")
}

// eventually polls until ok returns nil, and returns its last error if it never does.
func eventually(ctx context.Context, limit time.Duration, ok func() error) error {
	deadline := time.Now().Add(limit)
	for {
		err := ok()
		if err == nil || time.Now().After(deadline) || ctx.Err() != nil {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func fileIs(name, want string) func() error {
	return func() error {
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		if string(data) != want {
			return fmt.Errorf("%s holds %d other bytes: %.200q", name, len(data), data)
		}
		return nil
	}
}

func random(n int) []byte {
	p := make([]byte, n)
	rand.Read(p)
	return p
}
