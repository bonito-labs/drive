// Package config is what this machine remembers about the servers it uses.
package config

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// Config is what this machine remembers: servers it signed in to and the default drive.
type Config struct {
	Servers []Server `json:"servers"`
	Default string   `json:"default,omitempty"` // "server-name/drive" or drive

	dir      string
	env      *Server // from BONITO_URL, used instead of Servers and never saved
	envDrive string
}

// Server is one server and the token for it.
type Server struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	MountOrigin string `json:"mount_origin,omitempty"` // address before a verified server move
	Token       string `json:"token"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Drive       string `json:"drive,omitempty"` // default drive there
}

// MoveTo keeps the mount identity when the same server changes address.
func (s *Server) MoveTo(url string) {
	if s.MountOrigin == "" && s.URL != url {
		s.MountOrigin = strings.TrimRight(s.URL, "/")
	}
	s.URL = url
}

// ErrNoServer means there is nothing to talk to yet.
var ErrNoServer = errors.New("Not signed in to a server. Run bonito up to start one here, or bonito login URL.")

const fileName = "config.json"

// Load reads the saved config and applies the environment. A missing file is an empty config.
func Load(getenv func(string) string) (*Config, error) {
	url, token := getenv("BONITO_URL"), getenv("BONITO_TOKEN")
	c := &Config{}
	dir, err := Folder(getenv)
	switch {
	case err == nil:
		if c, err = read(dir); err != nil {
			return nil, err
		}
	case url == "" || token == "":
		return nil, err
	}
	c.envDrive = getenv("BONITO_DRIVE")
	switch {
	case url != "" && token != "":
		c.env = &Server{URL: url, Token: token}
		if s, ok := c.byURL(url); ok {
			c.env.Fingerprint = s.Fingerprint
			c.env.MountOrigin = s.MountOrigin
		}
	case url != "":
		s, ok := c.byURL(url)
		if !ok {
			return nil, errors.New("BONITO_URL is set without BONITO_TOKEN, and no saved server has that address. Set BONITO_TOKEN too, or run bonito login URL.")
		}
		c.env = &s
	case token != "":
		return nil, errors.New("BONITO_TOKEN is set without BONITO_URL. Set both, or unset BONITO_TOKEN.")
	}
	return c, nil
}

// Folder is where the config is kept, whether or not there is one.
func Folder(getenv func(string) string) (string, error) {
	if dir := getenv("BONITO_HOME"); dir != "" {
		return dir, nil
	}
	var base, need string
	switch runtime.GOOS {
	case "windows":
		base, need = getenv("AppData"), "AppData"
	case "darwin", "ios":
		need = "HOME"
		if home := getenv("HOME"); home != "" {
			base = filepath.Join(home, "Library", "Application Support")
		}
	default:
		base, need = getenv("XDG_CONFIG_HOME"), "HOME"
		if home := getenv("HOME"); !filepath.IsAbs(base) {
			base = ""
			if home != "" {
				base = filepath.Join(home, ".config")
			}
		}
	}
	if base == "" {
		return "", fmt.Errorf("Cannot find the config folder because %s is not set. Set BONITO_HOME to a folder.", need)
	}
	return filepath.Join(base, "bonito"), nil
}

func read(dir string) (*Config, error) {
	c := &Config{dir: dir}
	path := filepath.Join(dir, fileName)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, fmt.Errorf("Cannot read %s: %w", path, err)
	}
	err = json.Unmarshal(data, &c)
	if err == nil && c == nil {
		err = errors.New("expected a config object, got null")
	}
	if err != nil {
		return nil, fmt.Errorf("%s is damaged. Fix it, or move it somewhere else and run bonito login URL again. (%w)", path, err)
	}
	return c, nil
}

// Use makes Pick choose this server instead of the saved ones.
func (c *Config) Use(s Server) { c.env = &s }

// Dir is the folder the config is kept in.
func (c *Config) Dir() string { return c.dir }

// Save replaces the config file. Use Update to change it, so that another
// process saving at the same time is not lost.
func (c *Config) Save() error {
	if c.dir == "" {
		return errors.New("There is no config folder to save to. Set BONITO_HOME to a folder.")
	}
	if _, err := read(c.dir); err != nil {
		return err
	}
	if err := makeFolder(c.dir); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	// CreateTemp makes the file 0600, so the rename also tightens a wider one.
	f, err := os.CreateTemp(c.dir, fileName+".*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(data, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(c.dir, fileName)); err != nil {
		return err
	}
	// Not every system can sync a folder, and the new file is already in place.
	if d, err := os.Open(c.dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

func makeFolder(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		return os.Chmod(dir, 0o700)
	}
	return nil
}

// Set adds a server, or replaces the one with the same name.
func (c *Config) Set(s Server) {
	// A new alias at the current address must follow the same journal
	// through later moves, even if the original name is removed.
	if s.MountOrigin == "" {
		if old, ok := c.byURL(s.URL); ok {
			s.MountOrigin = old.MountOrigin
		}
	}
	if i := c.index(s.Name); i >= 0 {
		c.Servers[i] = s
		return
	}
	c.Servers = append(c.Servers, s)
}

// Remove forgets a server and says whether there was one.
func (c *Config) Remove(name string) bool {
	i := c.index(name)
	if i < 0 {
		return false
	}
	c.Servers = slices.Delete(c.Servers, i, i+1)
	if server, _ := split(c.Default); server == name {
		c.Default = ""
	}
	return true
}

// Pick chooses the server and drive for a name, which is "server/drive", a
// drive name or empty. A draft is named "drive/draft", with or without a
// server in front. The drive is empty when nothing chooses one.
func (c *Config) Pick(name string) (server Server, drive string, err error) {
	name = cmp.Or(name, c.envDrive)
	serverName, drive := split(name)
	unknown := ""
	// Only a two-part name can also mean drive/draft.
	if serverName != "" && drive != "" && !strings.Contains(drive, "/") &&
		c.index(serverName) < 0 && (c.env == nil || serverName != c.env.Name) {
		serverName, drive, unknown = "", name, serverName
	}
	if c.env != nil {
		if serverName != "" && serverName != c.env.Name {
			return Server{}, "", fmt.Errorf("BONITO_URL is set, so the saved server %s is not used. Unset BONITO_URL, or give only the drive name.", printable(serverName))
		}
		return *c.env, cmp.Or(drive, c.env.Drive), nil
	}
	if len(c.Servers) == 0 {
		return Server{}, "", ErrNoServer
	}

	defServer, defDrive := split(c.Default)
	if defServer != "" && c.index(defServer) < 0 {
		defServer, defDrive = "", ""
	}
	if name == "" {
		drive = defDrive
	}
	serverName = cmp.Or(serverName, defServer)

	var i int
	switch {
	case serverName != "":
		if i = c.index(serverName); i < 0 {
			return Server{}, "", fmt.Errorf("There is no server called %s. You have: %s.", printable(serverName), c.list())
		}
		if serverName == defServer {
			drive = cmp.Or(drive, defDrive)
		}
	case len(c.Servers) == 1:
		i = 0
	default:
		matches := 0
		for j, s := range c.Servers {
			if drive != "" && s.Drive == cmp.Or(unknown, drive) {
				i, matches = j, matches+1
			}
		}
		if matches != 1 && unknown != "" {
			return Server{}, "", fmt.Errorf("There is no server called %s. You have: %s. If that is a drive, put its server in front: %s/%s.",
				printable(unknown), c.list(), printable(c.Servers[0].Name), printable(name))
		}
		if matches != 1 {
			first := printable(c.Servers[0].Name)
			return Server{}, "", fmt.Errorf("Cannot tell which server you mean. You have: %s. Add --server %s, or name a drive as %s/%s.",
				c.list(), first, first, printable(cmp.Or(drive, c.Servers[0].Drive, "DRIVE")))
		}
	}
	return c.Servers[i], cmp.Or(drive, c.Servers[i].Drive), nil
}

func split(name string) (server, drive string) {
	if server, drive, ok := strings.Cut(name, "/"); ok {
		return server, drive
	}
	return "", name
}

func (c *Config) index(name string) int {
	return slices.IndexFunc(c.Servers, func(s Server) bool { return s.Name == name })
}

func (c *Config) byURL(url string) (Server, bool) {
	for _, s := range c.Servers {
		if strings.TrimRight(s.URL, "/") == strings.TrimRight(url, "/") {
			return s, true
		}
	}
	return Server{}, false
}

func (c *Config) list() string {
	names := make([]string, len(c.Servers))
	for i, s := range c.Servers {
		names[i] = printable(s.Name)
		if s.Drive != "" {
			names[i] += " (drive " + printable(s.Drive) + ")"
		}
	}
	return strings.Join(names, ", ")
}

// printable quotes a name only when it holds something a terminal would act on.
func printable(s string) string {
	if q := strconv.Quote(s); q[1:len(q)-1] != s {
		return q
	}
	return s
}
