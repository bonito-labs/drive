//go:build unix

package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The quickstart installs into ~/.local/bin, which sudo on Debian and Ubuntu does not search.
func TestReadmeServerCommandUnderSudo(t *testing.T) {
	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(readme), "\n## Run it on a server\n")
	command := regexp.MustCompile("(?s)```sh\n(.*?)```").FindStringSubmatch(section)
	if command == nil {
		t.Fatal("no command under Run it on a server")
	}
	root := t.TempDir()
	mine := filepath.Join(root, "home", ".local", "bin")
	sudo := filepath.Join(root, "sudo")
	for dir, files := range map[string]map[string]string{
		mine: {"bonito": "#!/bin/sh\necho \"ran $*\"\n"},
		sudo: {"sudo": "#!/bin/sh\nPATH=/usr/sbin:/usr/bin:/sbin:/bin exec \"$@\"\n"},
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	cmd := exec.Command("/bin/sh", "-ec", command[1])
	cmd.Env = []string{"PATH=" + sudo + ":" + mine + ":/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != "ran up --domain drive.example.com\n" {
		t.Fatalf("%q: %v: %s", command[1], err, out)
	}
}
