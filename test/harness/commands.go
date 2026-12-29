//go:build unix

package harness

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Every assumption about the bonito command line is in this file.

// Environment variables a client reads, from the config seam in the spec.
const (
	EnvHome  = "BONITO_HOME"
	EnvURL   = "BONITO_URL"
	EnvToken = "BONITO_TOKEN"
	EnvDrive = "BONITO_DRIVE"
)

// HelpArgs prints the command list.
func HelpArgs() []string { return []string{"help"} }

// VersionArgs prints the build.
func VersionArgs() []string { return []string{"version"} }

// ServeArgs starts a server on addr that keeps everything in data.
func ServeArgs(data, addr string) []string {
	return []string{"serve", "--data", data, "--listen", addr}
}

// ProbePath answers any request, authorized or not, once the server is up.
const ProbePath = "/v1/me"

// OwnerToken is the token a first start saves to sign in its own computer, in
// that computer's config under BONITO_HOME. It is "" if there is none.
func OwnerToken(bonitoHome, url string) string {
	data, err := os.ReadFile(filepath.Join(bonitoHome, "config.json"))
	if err != nil {
		return ""
	}
	var saved struct {
		Servers []struct{ URL, Token string }
	}
	if json.Unmarshal(data, &saved) != nil {
		return ""
	}
	for _, server := range saved.Servers {
		if server.URL == url {
			return server.Token
		}
	}
	return ""
}

// CreateDriveArgs makes a drive.
func CreateDriveArgs(name string) []string { return []string{"drive", "create", name} }

// PutArgs writes standard input to a new file in the drive named by EnvDrive.
func PutArgs(path string) []string { return []string{"put", "-", path} }

// MountArgs shows a drive in a folder and returns once it is there.
func MountArgs(drive, dir string) []string { return []string{"mount", drive, dir} }

// UnmountArgs takes the folder away again.
func UnmountArgs(dir string) []string { return []string{"unmount", dir} }

// CatArgs prints a file.
func CatArgs(path string) []string { return []string{"cat", path} }

var helpLine = regexp.MustCompile(`^  (\S+(?: \S+)*)\s{2,}\S`)

// ParseCommands reads the command names out of the help text.
func ParseCommands(help string) map[string]bool {
	found := map[string]bool{}
	listing := false
	for scan := bufio.NewScanner(strings.NewReader(help)); scan.Scan(); {
		line := scan.Text()
		switch {
		case line == "Commands:":
			listing = true
		case !listing:
		case line == "":
			return found
		default:
			if m := helpLine.FindStringSubmatch(line); m != nil {
				found[m[1]] = true
			} else if name := strings.TrimSpace(line); name != "" {
				found[strings.Fields(name)[0]] = true
			}
		}
	}
	return found
}

// Commands asks a binary which commands it has.
func Commands(ctx context.Context, home *Home) (map[string]bool, error) {
	stdout, stderr, exit, err := home.Run(ctx, HelpArgs()...)
	if err != nil {
		return nil, err
	}
	if exit != 0 {
		return nil, &ExitError{Args: HelpArgs(), Exit: exit, Stderr: stderr}
	}
	return ParseCommands(stdout), nil
}
