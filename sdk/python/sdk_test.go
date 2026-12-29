// Package python_test runs the Python SDK's tests against a server built from
// this tree, so that go test ./... covers it.
package python_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestPythonSDK(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	if exec.Command(python, "-c", "import sys; sys.exit(sys.version_info < (3, 10))").Run() != nil {
		t.Skip("python3 is older than 3.10")
	}
	bin := filepath.Join(t.TempDir(), "bonito")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/bonito-labs/drive/cmd/bonito").CombinedOutput(); err != nil {
		t.Fatalf("building bonito: %v\n%s", err, out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-m", "unittest", "discover", "-s", "tests")
	cmd.Env = append(os.Environ(), "BONITO_BIN="+bin, "PYTHONDONTWRITEBYTECODE=1")
	if testing.Short() {
		cmd.Env = append(cmd.Env, "BONITO_SDK_QUICK=1")
	}
	// An interrupt lets Python stop the servers it started.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 20 * time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
