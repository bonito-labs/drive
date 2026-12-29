package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

// The test runs itself again on a console of its own, without a window, as it
// may have none. There it also looks at input that is not a person.
func TestIsTerminalWindows(t *testing.T) {
	if os.Getenv("BONITO_TEST_CONSOLE") == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestIsTerminalWindows$", "-test.v")
		cmd.Env = append(os.Environ(), "BONITO_TEST_CONSOLE=1")
		cmd.Stdin = strings.NewReader("y\n")
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS: TestIsTerminalWindows") {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	if isTerminal(os.Stdin) {
		t.Error("a pipe is taken for a person")
	}
	file := filepath.Join(t.TempDir(), "yes")
	if err := os.WriteFile(file, []byte("y\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"CONIN$": true, os.DevNull: false, file: false} {
		f, err := os.OpenFile(name, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := isTerminal(f); got != want {
			t.Errorf("isTerminal(%s) = %v, want %v", name, got, want)
		}
		f.Close()
	}
}
