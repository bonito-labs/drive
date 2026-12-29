//go:build unix

// Package harness runs real bonito processes for tests and benchmarks: a
// server, client machines with throwaway homes and a proxy between them.
package harness

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

var builds struct {
	sync.Mutex
	dir   string
	paths map[bool]string
}

// Build builds ./cmd/bonito once per process and returns the binary.
// BONITO_BIN, if set, is used instead.
func Build(ctx context.Context) (string, error) { return build(ctx, false) }

// BuildRace is Build with the race detector. BONITO_BIN_RACE overrides it.
func BuildRace(ctx context.Context) (string, error) { return build(ctx, true) }

func build(ctx context.Context, race bool) (string, error) {
	override := "BONITO_BIN"
	if race {
		override = "BONITO_BIN_RACE"
	}
	if path := os.Getenv(override); path != "" {
		abs, err := filepath.Abs(path)
		if err == nil {
			_, err = os.Stat(abs)
		}
		if err != nil {
			return "", fmt.Errorf("%s: %w", override, err)
		}
		return abs, nil
	}
	builds.Lock()
	defer builds.Unlock()
	if path := builds.paths[race]; path != "" {
		return path, nil
	}
	root, err := ModuleRoot(ctx)
	if err != nil {
		return "", err
	}
	if builds.dir == "" {
		if builds.dir, err = os.MkdirTemp("", "bonito-bin-"); err != nil {
			return "", err
		}
		// The watchdog removes the folder if this process dies first.
		if err := watch("temp", builds.dir); err != nil {
			return "", err
		}
	}
	args := []string{"build"}
	out := filepath.Join(builds.dir, "bonito")
	if race {
		args = append(args, "-race")
		out += "-race"
	}
	cmd := exec.CommandContext(ctx, "go", append(args, "-o", out, "./cmd/bonito")...)
	cmd.Dir = root
	if race {
		cmd.Env = append(os.Environ(), "CGO_ENABLED=1")
	}
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build ./cmd/bonito: %w\n%s", err, tail(string(output), 40))
	}
	if builds.paths == nil {
		builds.paths = map[bool]string{}
	}
	builds.paths[race] = out
	return out, nil
}

// ModuleRoot is the folder that holds go.mod, found from the working folder.
func ModuleRoot(ctx context.Context) (string, error) {
	output, err := exec.CommandContext(ctx, "go", "env", "GOMOD").Output()
	if err != nil {
		return "", fmt.Errorf("go env GOMOD: %w", err)
	}
	mod := strings.TrimSpace(string(output))
	if mod == "" || mod == os.DevNull {
		return "", fmt.Errorf("run this from inside the bonito source tree, or set BONITO_BIN")
	}
	return filepath.Dir(mod), nil
}

// Cleanup removes the binaries this process built. Call it last, from TestMain
// or the end of main.
func Cleanup() {
	builds.Lock()
	defer builds.Unlock()
	if builds.dir != "" {
		os.RemoveAll(builds.dir)
		builds.dir, builds.paths = "", nil
	}
}
