//go:build unix

package apps

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/text/unicode/norm"
)

type check struct {
	name   string
	limit  time.Duration
	work   func(*C)
	verify func(*C) // more than comparing what work wanted
}

func checks() []*check {
	return slices.Concat(fileChecks(), saveChecks(), programChecks())
}

func find(name string) *check {
	for _, c := range checks() {
		if c.name == name {
			return c
		}
	}
	return nil
}

// state is what a helper process leaves for the test process.
type state struct {
	Status  string
	Message string
	Notes   []string
	Wants   []want
	seconds float64
}

// want is one thing that must still be true later.
type want struct {
	Kind   string // file, parts, dir, link, absent or tree
	Path   string
	Sum    string            `json:",omitempty"`
	Size   int64             `json:",omitempty"`
	Mode   fs.FileMode       `json:",omitempty"`
	Time   int64             `json:",omitempty"`
	Target string            `json:",omitempty"`
	Names  []string          `json:",omitempty"`
	Parts  []part            `json:",omitempty"`
	Tree   map[string]string `json:",omitempty"`
}

type part struct {
	Off  int64
	Data []byte
}

// C is a check running in its helper process.
type C struct {
	Root    string // the check's own folder, inside the folder under test
	Scratch string // local disk
	state   state
	phase   string
	mu      sync.Mutex
}

type stop struct{}

func init() {
	if role := os.Getenv(envRole); role != "" {
		os.Unsetenv(envRole)
		runRole(role, os.Args[1:])
		os.Exit(0)
	}
	name := os.Getenv(envCheck)
	if name == "" {
		return
	}
	os.Unsetenv(envCheck)
	runHelper(name, os.Getenv(envPhase), os.Getenv(envRoot), os.Getenv(envWork))
	os.Exit(0)
}

func runHelper(name, phase, root, work string) {
	c := &C{Scratch: work, phase: phase}
	statePath := filepath.Join(work, phase+".json")
	finish := func() {
		if c.state.Status == "" {
			c.state.Status = "pass"
			if c.state.Message != "" {
				c.state.Status = "fail"
			}
		}
		data, err := json.Marshal(c.state)
		if err == nil {
			err = os.WriteFile(statePath, data, 0o600)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	defer finish()
	defer func() {
		if p := recover(); p != nil {
			if _, ok := p.(stop); !ok {
				c.Errorf("panic: %v", p)
			}
		}
	}()
	switch name {
	case "@setup":
		c.Must(os.Mkdir(root, 0o755))
		return
	case "@probe":
		_, err := os.ReadDir(filepath.Dir(root))
		c.Must(err)
		return
	case "@cleanup":
		c.Must(removeAll(root))
		return
	}
	chk := find(name)
	if chk == nil {
		c.Fatalf("no check %q", name)
	}
	c.Root = filepath.Join(root, name)
	if phase == "work" {
		c.Must(os.Mkdir(c.Root, 0o755))
		c.Must(os.Chdir(c.Root))
		chk.work(c)
		return
	}
	var done state
	data, err := os.ReadFile(filepath.Join(work, "work.json"))
	c.Must(err)
	c.Must(json.Unmarshal(data, &done))
	c.Must(os.Chdir(c.Root))
	for _, w := range done.Wants {
		c.compare(w)
	}
	if chk.verify != nil && c.state.Message == "" {
		chk.verify(c)
	}
}

// removeAll also removes what programs made read-only, as git and go do.
func removeAll(dir string) error {
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			os.Chmod(p, 0o755)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// Errorf records a failure and goes on.
func (c *C) Errorf(format string, args ...any) {
	m := fmt.Sprintf(format, args...)
	fmt.Fprintln(os.Stderr, "FAIL:", m)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state.Message != "" {
		if len(c.state.Message) > 4000 {
			return
		}
		m = c.state.Message + "\n" + m
	}
	c.state.Message = m
}

// Fatalf records a failure and ends the check.
func (c *C) Fatalf(format string, args ...any) {
	c.Errorf(format, args...)
	panic(stop{})
}

func (c *C) Skipf(format string, args ...any) {
	c.state.Status, c.state.Message = "skip", fmt.Sprintf(format, args...)
	panic(stop{})
}

func (c *C) Must(err error) {
	if err != nil {
		c.Fatalf("%s", c.short(err.Error()))
	}
}

func (c *C) short(s string) string {
	if c.Root != "" {
		s = strings.ReplaceAll(s, c.Root+"/", "")
	}
	return s
}

func (c *C) Notef(format string, args ...any) {
	c.state.Notes = append(c.state.Notes, fmt.Sprintf(format, args...))
}

// Step names what is about to happen, so that a hang says where it was.
func (c *C) Step(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "doing: "+format+"\n", args...)
}

func (c *C) Path(rel string) string { return filepath.Join(c.Root, rel) }

func (c *C) Write(rel string, data []byte) {
	c.Must(os.WriteFile(c.Path(rel), data, 0o644))
}

func (c *C) Read(rel string) []byte {
	data, err := os.ReadFile(c.Path(rel))
	c.Must(err)
	return data
}

// Same fails unless the file holds exactly data now.
func (c *C) Same(rel string, data []byte) {
	if got := c.Read(rel); !bytes.Equal(got, data) {
		c.Fatalf("%s holds %s, want %s", rel, describe(got), describe(data))
	}
}

func describe(b []byte) string {
	if len(b) <= 40 {
		return fmt.Sprintf("%q", b)
	}
	return fmt.Sprintf("%d bytes starting %q (sha256 %.12s)", len(b), b[:20], sum(b))
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func random(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

func (c *C) add(w want) {
	i := slices.IndexFunc(c.state.Wants, func(o want) bool { return o.Path == w.Path && (o.Kind == "dir") == (w.Kind == "dir") })
	if i >= 0 {
		c.state.Wants[i] = w
		return
	}
	c.state.Wants = append(c.state.Wants, w)
}

// WantFile checks the file now and records that it stays so.
func (c *C) WantFile(rel string, data []byte) {
	c.Same(rel, data)
	c.add(want{Kind: "file", Path: rel, Sum: sum(data), Size: int64(len(data))})
}

// WantMode records the permission bits of a file already wanted.
func (c *C) WantMode(rel string, mode fs.FileMode) { c.wanted(rel).Mode = mode }

// WantTime records the modification time of a file already wanted.
func (c *C) WantTime(rel string, t time.Time) { c.wanted(rel).Time = t.UnixNano() }

func (c *C) wanted(rel string) *want {
	for i := range c.state.Wants {
		if w := &c.state.Wants[i]; w.Path == rel && w.Kind == "file" {
			return w
		}
	}
	c.Fatalf("test bug: %s is not wanted yet", rel)
	return nil
}

// WantParts is for files too large to read whole.
func (c *C) WantParts(rel string, size int64, parts ...part) {
	w := want{Kind: "parts", Path: rel, Size: size, Parts: parts}
	c.compare(w)
	c.add(w)
}

// WantNames records that a folder lists exactly these names.
func (c *C) WantNames(rel string, names ...string) {
	for i := range names {
		names[i] = norm.NFC.String(names[i])
	}
	slices.Sort(names)
	w := want{Kind: "dir", Path: rel, Names: names}
	c.compare(w)
	c.add(w)
}

func (c *C) WantAbsent(rel string) {
	w := want{Kind: "absent", Path: rel}
	c.compare(w)
	c.add(w)
}

func (c *C) WantLink(rel, target string) {
	w := want{Kind: "link", Path: rel, Target: target}
	c.compare(w)
	c.add(w)
}

// WantTree records everything below a folder as it is now, for what programs
// make.
func (c *C) WantTree(rel string) {
	c.add(want{Kind: "tree", Path: rel, Tree: c.tree(c.Path(rel))})
}

// noise is what macOS adds by itself: AppleDouble files hold extended
// attributes where a file system has none.
func noise(name string) bool { return name == ".DS_Store" || strings.HasPrefix(name, "._") }

// names lists a folder as a set, failing on a name that appears twice.
func (c *C) names(dir string) []string {
	f, err := os.Open(dir)
	c.Must(err)
	defer f.Close()
	raw, err := f.Readdirnames(-1)
	c.Must(err)
	var out []string
	for _, n := range raw {
		if !noise(n) {
			out = append(out, norm.NFC.String(n))
		}
	}
	slices.Sort(out)
	for i := 1; i < len(out); i++ {
		if out[i] == out[i-1] {
			c.Fatalf("%s is listed twice in %s", out[i], c.short(dir))
		}
	}
	return out
}

// tree describes every entry under dir: kind, size, content and executable bit.
func (c *C) tree(dir string) map[string]string {
	out := map[string]string{}
	c.Must(filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		if noise(d.Name()) {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = norm.NFC.String(rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			out[rel] = "folder"
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			out[rel] = "link to " + target
			return err
		default:
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer f.Close()
			h := sha256.New()
			n, err := io.Copy(h, f)
			if err != nil {
				return err
			}
			out[rel] = fmt.Sprintf("file of %d bytes %.16x exec=%t", n, h.Sum(nil), info.Mode()&0o100 != 0)
			if n != info.Size() {
				return fmt.Errorf("%s: stat says %d bytes, reading gives %d", rel, info.Size(), n)
			}
		}
		return nil
	}))
	return out
}

// SameTree fails with the first few differences.
func (c *C) SameTree(what string, got, want map[string]string) {
	var diff []string
	for k, v := range want {
		if got[k] != v {
			diff = append(diff, fmt.Sprintf("%s: %s, want %s", k, orMissing(got[k]), v))
		}
	}
	for k, v := range got {
		if _, ok := want[k]; !ok {
			diff = append(diff, fmt.Sprintf("%s: unexpected %s", k, v))
		}
	}
	if len(diff) > 0 {
		slices.Sort(diff)
		c.Fatalf("%s differs in %d entries: %s", what, len(diff), strings.Join(diff[:min(len(diff), 5)], "; "))
	}
}

func orMissing(s string) string {
	if s == "" {
		return "missing"
	}
	return s
}

func (c *C) compare(w want) {
	p := c.Path(w.Path)
	c.Step("compare %s %s", w.Kind, w.Path)
	switch w.Kind {
	case "absent":
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			c.Errorf("%s should not exist (lstat: %v)", w.Path, err)
		}
	case "link":
		if target, err := os.Readlink(p); err != nil || target != w.Target {
			c.Errorf("link %s: points at %q (%v), want %q", w.Path, target, err, w.Target)
		}
	case "dir":
		got := c.names(p)
		if !slices.Equal(got, w.Names) {
			c.Errorf("folder %s lists %d names %s, want %d %s", orDot(w.Path), len(got), sample(got, w.Names), len(w.Names), sample(w.Names, got))
		}
	case "tree":
		c.SameTree(w.Path, c.tree(p), w.Tree)
	case "parts":
		f, err := os.Open(p)
		c.Must(err)
		defer f.Close()
		info, err := f.Stat()
		c.Must(err)
		if info.Size() != w.Size {
			c.Errorf("%s is %d bytes, want %d", w.Path, info.Size(), w.Size)
		}
		for _, part := range w.Parts {
			got := make([]byte, len(part.Data))
			if _, err := f.ReadAt(got, part.Off); err != nil {
				c.Errorf("%s at %d: %v", w.Path, part.Off, err)
			} else if !bytes.Equal(got, part.Data) {
				c.Errorf("%s at %d holds %s, want %s", w.Path, part.Off, describe(got), describe(part.Data))
			}
		}
	case "file":
		data, err := os.ReadFile(p)
		if err != nil {
			c.Errorf("%s", c.short(err.Error()))
			return
		}
		info, err := os.Stat(p)
		c.Must(err)
		if int64(len(data)) != w.Size || sum(data) != w.Sum {
			c.Errorf("%s holds %s, want %d bytes with sha256 %.12s", w.Path, describe(data), w.Size, w.Sum)
		}
		if info.Size() != w.Size {
			c.Errorf("%s: stat says %d bytes, want %d", w.Path, info.Size(), w.Size)
		}
		if w.Mode != 0 && info.Mode().Perm() != w.Mode {
			c.Errorf("%s has mode %o, want %o", w.Path, info.Mode().Perm(), w.Mode)
		}
		if w.Time != 0 {
			if d := info.ModTime().Sub(time.Unix(0, w.Time)); d >= time.Second || d <= -time.Second {
				c.Errorf("%s was modified %s, want %s", w.Path, info.ModTime().UTC(), time.Unix(0, w.Time).UTC())
			}
		}
	}
}

func orDot(s string) string {
	if s == "" {
		return "."
	}
	return s
}

// sample shows a few names of a that b lacks.
func sample(a, b []string) string {
	var only []string
	for _, n := range a {
		if _, ok := slices.BinarySearch(b, n); !ok && len(only) < 4 {
			only = append(only, n)
		}
	}
	return fmt.Sprintf("%q", only)
}

// Look finds a program or skips the check.
func (c *C) Look(name string, also ...string) string {
	if p := os.Getenv("BONITO_APPS_" + strings.ToUpper(name)); p != "" {
		return p
	}
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	for _, pattern := range also {
		if found, _ := filepath.Glob(pattern); len(found) > 0 {
			return found[0]
		}
	}
	c.Skipf("%s is not installed", name)
	return ""
}

// appEnv is the whole environment of a program under test: a throwaway home, so
// that nothing of the person's own settings is read or written.
func (c *C) appEnv() []string {
	home := filepath.Join(c.Scratch, "home")
	tmp := filepath.Join(c.Scratch, "tmp")
	c.Must(os.MkdirAll(home, 0o700))
	c.Must(os.MkdirAll(tmp, 0o700))
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + tmp, "LANG=en_US.UTF-8",
		"XDG_CONFIG_HOME=" + home + "/.config", "XDG_CACHE_HOME=" + home + "/.cache", "XDG_DATA_HOME=" + home + "/.local/share",
		"XDG_STATE_HOME=" + home + "/.local/state",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
		// A gc left running in the background would outlive the check.
		"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=gc.autoDetach", "GIT_CONFIG_VALUE_0=false",
		"GIT_CONFIG_KEY_1=init.defaultBranch", "GIT_CONFIG_VALUE_1=main",
		"npm_config_cache=" + home + "/.npm", "npm_config_userconfig=" + home + "/.npmrc", "npm_config_update_notifier=false",
		"PYTHONDONTWRITEBYTECODE=1",
	}
	return env
}

// command is a program run in the check's folder. It stays in the helper's
// process group, which the test kills as a whole.
func (c *C) command(ctx context.Context, argv ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = c.Root
	cmd.Env = c.appEnv()
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

// Try runs a program and returns what it printed.
func (c *C) Try(argv ...string) (stdout, stderr string, err error) {
	return c.TryCmd(c.command(context.Background(), argv...))
}

func (c *C) TryCmd(cmd *exec.Cmd) (string, string, error) {
	c.Step("%s", strings.Join(cmd.Args, " "))
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	return out.String(), errOut.String(), err
}

// Cmd runs a program that must succeed.
func (c *C) Cmd(argv ...string) string { return c.RunCmd(c.command(context.Background(), argv...)) }

func (c *C) RunCmd(cmd *exec.Cmd) string {
	out, errOut, err := c.TryCmd(cmd)
	if err != nil {
		msg := strings.TrimSpace(errOut + out)
		if len(msg) > 800 {
			msg = "..." + msg[len(msg)-800:]
		}
		c.Fatalf("%s %s: %v: %s", filepath.Base(cmd.Args[0]), c.short(strings.Join(cmd.Args[1:], " ")), err, c.short(msg))
	}
	return out
}

// Roles are the other process of a check that needs two.
const envRole = "BONITO_APPS_ROLE"

func (c *C) role(name string, args ...string) *exec.Cmd {
	self, err := os.Executable()
	c.Must(err)
	cmd := exec.Command(self, args...)
	cmd.Env = append(os.Environ(), envRole+"="+name)
	cmd.Dir = c.Root
	cmd.Stderr = os.Stderr
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

// exitCode of a finished command, -1 for one that did not run or was killed.
func exitCode(err error) int {
	var e *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &e):
		return e.ExitCode()
	}
	return -1
}

func errno(err error) syscall.Errno {
	var n syscall.Errno
	errors.As(err, &n)
	return n
}
