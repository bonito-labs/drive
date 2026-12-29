//go:build unix

package apps

import (
	"context"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var (
	dirFlag      = flag.String("apps.dir", "", "`folder` to check, such as a mount; default: a local folder as the control")
	cannotFlag   = flag.String("apps.cannot", "", "`check=reason;...` that the folder is known to fail")
	reopenFlag   = flag.String("apps.reopen", "", "shell `command` that closes and opens the folder again")
	baselineFlag = flag.String("apps.baseline", "", "`JSON` of the control run, to compare times")
	jsonFlag     = flag.String("apps.json", "", "`file` for the results")
	finderFlag   = flag.Bool("apps.finder", false, "also copy with the Finder, which asks to control it the first time")
	onlyFlag     = flag.String("apps.only", "", "comma-separated `checks` to run")
	scaleFlag    = flag.Float64("apps.scale", 1, "stretch every time limit by this `factor`")
)

func options(t *testing.T) Options {
	opt := Options{Baseline: *baselineFlag, JSON: *jsonFlag, Finder: *finderFlag, Scale: *scaleFlag, Cannot: map[string]string{}}
	for _, pair := range strings.Split(*cannotFlag, ";") {
		if name, reason, ok := strings.Cut(pair, "="); ok && reason != "" {
			opt.Cannot[name] = reason
		} else if pair != "" {
			t.Fatalf("-apps.cannot: %q needs a reason, as check=reason", pair)
		}
	}
	if *onlyFlag != "" {
		opt.Only = strings.Split(*onlyFlag, ",")
	}
	return opt
}

func TestRealApps(t *testing.T) {
	if testing.Short() {
		t.Skip("runs real programs")
	}
	opt := options(t)
	if command := *reopenFlag; command != "" {
		opt.Reopen = func(ctx context.Context) error {
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			return cmd.Run()
		}
	}
	dir := *dirFlag
	if dir == "" {
		// A folder of its own inside, for the repository around it.
		dir = filepath.Join(t.TempDir(), "folder")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	Run(t, dir, opt)
}
