package cli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bonito-labs/drive/internal/cloud"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/store"
)

// ownFolders are Bonito's own folders on this computer. They hold sign-ins, the
// key to the cloud storage and what everyone has on the server, which nobody
// who can read a drive may get.
type ownFolders struct {
	folders []fs.FileInfo
	secrets []fs.FileInfo // files with sign-ins or keys, which can also have a name elsewhere
	// around are homes that hold all of a person's files, as with BONITO_HOME=$HOME.
	// Only what Bonito made in them is its own.
	around []fs.FileInfo
}

const ownFolder = "Bonito's own folders"

// madeAtHome are the folders that Bonito makes in its home.
var madeAtHome = []string{"server", "cloud", "agents", "reads", mountsFolder}

func findOwn(env Env) (own ownFolders) {
	usual := func(name string) string {
		if name == "BONITO_HOME" {
			return ""
		}
		return env.Getenv(name)
	}
	add := func(dir string) {
		if info, err := os.Stat(dir); dir != "" && err == nil && info.IsDir() {
			own.folders = append(own.folders, info)
		}
	}
	for _, getenv := range []func(string) string{env.Getenv, usual} {
		home, err := config.Folder(getenv)
		if err != nil {
			continue
		}
		info, err := os.Stat(home)
		if err != nil {
			continue
		}
		secrets := []string{filepath.Join(home, "config.json"), filepath.Join(home, "config.held")}
		for _, dir := range []string{"cloud", "agents"} {
			inside, _ := os.ReadDir(filepath.Join(home, dir))
			for _, e := range inside {
				secrets = append(secrets, filepath.Join(home, dir, e.Name()))
			}
		}
		for _, dir := range []string{filepath.Join(home, "server"), readAutostart(home).Server} {
			if dir != "" {
				aside, _ := filepath.Glob(filepath.Join(dir, "before-cloud-*", bucketKeys))
				secrets = append(append(secrets, filepath.Join(dir, bucketKeys)), aside...)
			}
		}
		for _, name := range secrets {
			if info, err := os.Stat(name); err == nil && info.Mode().IsRegular() {
				own.secrets = append(own.secrets, info)
			}
		}
		add(readAutostart(home).Server)
		person, _ := os.UserHomeDir()
		if isAbove(info, cmp.Or(env.Getenv("HOME"), person)) {
			own.around = append(own.around, info)
			for _, name := range madeAtHome {
				add(filepath.Join(home, name))
			}
			continue
		}
		own.folders = append(own.folders, info)
		inside, _ := os.ReadDir(home)
		for _, e := range inside {
			if !e.IsDir() { // perhaps a link to a folder on another disk
				add(filepath.Join(home, e.Name()))
			}
		}
	}
	return own
}

// isAbove reports whether dir is path or a folder above it.
func isAbove(dir fs.FileInfo, path string) bool {
	for path != "" {
		if info, err := os.Stat(path); err == nil && os.SameFile(dir, info) {
			return true
		}
		up := filepath.Dir(path)
		if up == path {
			break
		}
		path = up
	}
	return false
}

func among(all []fs.FileInfo, info fs.FileInfo) bool {
	return slices.ContainsFunc(all, func(o fs.FileInfo) bool {
		// The size first, as Windows has to open a file to know it again.
		return (o.IsDir() || o.Size() == info.Size()) && os.SameFile(o, info)
	})
}

// has reports whether dir is one of them, or looks like that of another
// BONITO_HOME or --data.
func (own ownFolders) has(dir string, info fs.FileInfo) bool {
	if among(own.around, info) {
		return false
	}
	return among(own.folders, info) || isDatabase(filepath.Join(dir, "bonito.db")) || cloud.HasKey(dir) || hasSignIn(filepath.Join(dir, "config.json"))
}

// hasEntry is has for what a walk through a folder finds. It also knows files
// that hold a secret.
func (own ownFolders) hasEntry(name string, entry fs.DirEntry) bool {
	if !entry.IsDir() && !entry.Type().IsRegular() {
		return false
	}
	info, err := entry.Info()
	if err != nil {
		return false
	}
	if entry.IsDir() {
		return own.has(name, info)
	}
	return own.secret(name, info)
}

func (own ownFolders) secret(name string, info fs.FileInfo) bool {
	return among(own.secrets, info) || filepath.Base(name) == bucketKeys && store.IsKeys(bucketKeys, beginning(name, 1<<20))
}

// bucketKeys is the file in a data folder with the keys of the server's own bucket.
const bucketKeys = "bucket.json"

// isDatabase tells the data of a server from a file that only has its name.
func isDatabase(name string) bool {
	return string(beginning(name, len(databaseMagic))) == databaseMagic
}

const databaseMagic = "SQLite format 3\x00"

// hasSignIn reports whether a file is Bonito's config with a token in it. Other
// programs keep a config.json with servers too.
func hasSignIn(name string) bool { return signsIn(beginning(name, 1<<20)) }

func signsIn(content []byte) bool {
	var c config.Config
	return json.Unmarshal(content, &c) == nil &&
		slices.ContainsFunc(c.Servers, func(s config.Server) bool { return s.URL != "" && strings.HasPrefix(s.Token, "bon_") })
}

// beginning reads at most the first n bytes of an ordinary file.
func beginning(name string, n int) []byte {
	if !plain(name) {
		return nil
	}
	f, err := os.Open(name)
	if err != nil {
		return nil
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, int64(n)))
	return data
}

func plain(name string) bool {
	info, err := os.Lstat(name)
	return err == nil && info.Mode().IsRegular()
}

// refuse refuses a file or folder that is one of them or in one.
func (own ownFolders) refuse(shown string) error {
	full, err := filepath.Abs(shown)
	if err != nil {
		return err
	}
	ways := []string{full}
	if real, err := filepath.EvalSymlinks(full); err == nil && real != full {
		ways = append(ways, real)
	}
	for _, at := range ways {
		for {
			info, err := os.Stat(at)
			if err == nil && own.secret(at, info) {
				return fmt.Errorf("%s: this file holds Bonito's sign-ins or keys, so it stays on your computer. Nothing was uploaded.", oneLine(shown))
			}
			if err == nil && info.IsDir() && own.has(at, info) {
				return fmt.Errorf("%s: %s is Bonito's own folder. It holds sign-ins and keys, so it stays on your computer. Nothing was uploaded.", oneLine(shown), oneLine(at))
			}
			up := filepath.Dir(at)
			if up == at {
				break
			}
			at = up
		}
	}
	return nil
}

// childEnv is the environment for a program that Bonito starts, without the keys
// to a storage. Only a server that keeps files in a bucket of its own, and has no
// keys for it in its data folder, needs those of S3.
func childEnv(bucket bool) []string {
	return slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		switch strings.ToUpper(name) { // Windows does not tell the case apart
		case cloudKeyVar, "BONITO_SETUP_CODE", "BONITO_OIDC_CLIENT_SECRET":
			return true
		case "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN":
			return !bucket
		}
		return false
	})
}

// dropKeys takes those keys out of the environment of a command that never needs
// them and has other packages start programs of the system.
func dropKeys() {
	kept := map[string]bool{}
	name := func(v string) string { n, _, _ := strings.Cut(v, "="); return n }
	for _, v := range childEnv(false) {
		kept[name(v)] = true
	}
	for _, v := range os.Environ() {
		if n := name(v); n != "" && !kept[n] {
			os.Unsetenv(n)
		}
	}
}

// withoutKeys gives a program of the system the environment without those keys.
func withoutKeys(cmd *exec.Cmd) *exec.Cmd {
	cmd.Env = childEnv(false)
	return cmd
}
