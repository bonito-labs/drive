//go:build unix

package apps

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/test/harness"
)

var (
	gateFlag    = flag.Bool("apps.gate", false, "start a server, mount a drive in a throwaway home and check the mount")
	summaryFlag = flag.String("apps.summary", "", "`file` for one line saying how the gate run went")
)

const driveName = "apps"

// The command may stay in the foreground or leave a background process behind;
// both are handled.
func mountArgs(dir string) []string { return []string{"mount", driveName, dir} }

// The programs gate line 8 names. vim stands for itself; VS Code is its two
// save patterns.
var gateChecks = []string{"git-outer", "vim", "vscode-truncate", "vscode-atomic", "finder-copy", "ffmpeg", "ripgrep", "npm-install", "sqlite-journal"}

type mounted struct {
	t    *testing.T
	home *harness.Home
	dir  string
}

func (m *mounted) on() bool {
	points, err := m.home.Mounts()
	if err != nil {
		m.t.Fatal(err)
	}
	return slices.Contains(points, m.dir)
}

func (m *mounted) mount(ctx context.Context) error {
	proc, err := m.home.Start(mountArgs(m.dir)...)
	if err != nil {
		return err
	}
	deadline := time.After(30 * time.Second)
	for !m.on() {
		select {
		case <-proc.Done():
			if proc.Exit() != 0 {
				return fmt.Errorf("bonito %s: exit %d: %s%s", strings.Join(mountArgs(m.dir), " "), proc.Exit(), proc.Stdout(), proc.Stderr())
			}
		case <-deadline:
			return fmt.Errorf("nothing was mounted on %s within 30 s: %s%s", m.dir, proc.Stdout(), proc.Stderr())
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
			continue
		}
		select {
		case <-deadline:
			return fmt.Errorf("bonito mount ended but nothing is mounted on %s", m.dir)
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil
}

func TestGate(t *testing.T) {
	if !*gateFlag {
		t.Skip("run with -apps.gate, as scripts/gate/08-real-apps.sh does")
	}
	ctx := context.Background()
	bin, err := harness.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(harness.Cleanup)
	server, err := harness.Start(ctx, harness.Options{Bin: bin})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
	})
	home, err := harness.NewHome(bin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := home.Cleanup(); err != nil {
			t.Error(err)
		}
	})
	home.Setenv(harness.EnvURL, server.URL)
	home.Setenv(harness.EnvToken, server.Token)
	home.Setenv(harness.EnvDrive, driveName)
	if _, stderr, exit, err := home.Run(ctx, harness.CreateDriveArgs(driveName)...); err != nil || exit != 0 {
		t.Fatalf("cannot create a drive: exit %d: %s %v", exit, stderr, err)
	}
	m := &mounted{t: t, home: home, dir: filepath.Join(home.Dir, "mnt")}
	if err := os.Mkdir(m.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Registered last, so it runs before the server it mounts goes away.
	t.Cleanup(func() {
		if err := home.Unmount(); err != nil {
			t.Error(err)
		}
		if m.on() {
			t.Errorf("still mounted: %s", m.dir)
		}
	})
	if err := m.mount(ctx); err != nil {
		t.Fatal(err)
	}
	opt := options(t)
	opt.Reopen = func(ctx context.Context) error {
		if err := home.Unmount(); err != nil {
			return err
		}
		return m.mount(ctx)
	}
	report := Run(t, m.dir, opt)

	var unproven []string
	for _, row := range report.Checks {
		if row.Result == "skip" && slices.Contains(gateChecks, row.Check) {
			unproven = append(unproven, row.Check)
		}
	}
	line := fmt.Sprintf("%d passed, %d failed, %d skipped", report.Count("pass"), report.Count("fail"), report.Count("skip"))
	if len(unproven) > 0 {
		line += "\nnot run: " + strings.Join(unproven, ", ")
	}
	if *summaryFlag != "" {
		if err := os.WriteFile(*summaryFlag, []byte(line+"\n"), 0o644); err != nil {
			t.Error(err)
		}
	}
}
