package connect

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Change is one file to write or delete. Before and After are whole files and
// may hold private settings, so show Diff instead.
type Change struct {
	Path          string
	Before, After []byte
	Existed       bool
	Mode          fs.FileMode
	Delete        bool
}

// Plan is what Connect or Disconnect will do.
type Plan struct {
	Client  Client
	Changes []Change
	Notes   []string // what the person must still do

	KeptSkillNote string // also in Notes, worth showing even on an unchanged connection

	diff  []string
	prune []string // folders we made, to delete if they are empty
	token string
}

var secrets = regexp.MustCompile(`bon_[A-Za-z0-9_\-.~+/=]+|Bearer [^"'\s${}]+`)

// Diff shows the parts that change, and nothing else from the files.
func (p *Plan) Diff() string {
	out := strings.Join(p.diff, "")
	if p.token != "" {
		out = strings.ReplaceAll(out, p.token, "bon_…")
	}
	return secrets.ReplaceAllStringFunc(out, func(s string) string {
		if strings.HasPrefix(s, "Bearer ") {
			return "Bearer bon_…"
		}
		return "bon_…"
	})
}

func mark(b *strings.Builder, sign, text string) {
	if strings.Trim(text, " \t\r\n,") == "" {
		return
	}
	text = strings.Trim(strings.ReplaceAll(text, "\r", ""), "\n")
	for _, line := range strings.Split(text, "\n") {
		b.WriteString(sign + " " + line + "\n")
	}
}

func (p *Plan) showEdits(path string, before []byte, edits []edit) {
	var b strings.Builder
	b.WriteString("@@ " + path + "\n")
	for _, e := range edits {
		mark(&b, "-", string(before[e.at:e.end]))
		mark(&b, "+", e.text)
	}
	p.diff = append(p.diff, b.String())
}

// show prints the old entry and, unless after is nil, the new one.
func (p *Plan) show(path, old string, after []byte, c Client, name string) {
	var b strings.Builder
	b.WriteString("@@ " + path + "\n")
	mark(&b, "-", old)
	if after != nil {
		if doc, err := c.parse(after); err == nil {
			mark(&b, "+", doc.text(name))
		}
	}
	p.diff = append(p.diff, b.String())
}

var errChanged = errors.New("changed since the plan was made; run the command again")

// Apply writes the changes. If one fails, the earlier ones are put back.
func (p *Plan) Apply() (err error) {
	// Check everything before writing anything.
	skip := make([]bool, len(p.Changes))
	for i, c := range p.Changes {
		st, err := readState(c.Path)
		if err != nil {
			return err
		}
		switch {
		case !c.Delete && st.existed && bytes.Equal(st.data, c.After), c.Delete && !st.existed:
			skip[i] = true
		case st.existed != c.Existed || !bytes.Equal(st.data, c.Before):
			return fmt.Errorf("%s %w", c.Path, errChanged)
		case st.existed && st.mode&0o200 == 0:
			return fmt.Errorf("%s is read only; allow writing to it and try again", c.Path)
		}
	}
	var made []string
	done := 0
	defer func() {
		if err == nil {
			return
		}
		for i := done - 1; i >= 0; i-- {
			c := p.Changes[i]
			if skip[i] {
				continue
			}
			var back error
			if c.Existed {
				back = write(c.Path, c.Before, c.Mode, nil)
			} else if back = remove(c.Path); errors.Is(back, fs.ErrNotExist) {
				back = nil
			}
			if back != nil {
				err = fmt.Errorf("%w; %s could not be put back: %v", err, c.Path, back)
			}
		}
		prune(made)
	}()
	for i, c := range p.Changes {
		if skip[i] {
			done++
			continue
		}
		unchanged := func() error {
			st, err := readState(c.Path)
			if err != nil {
				return err
			}
			if st.existed != c.Existed || !bytes.Equal(st.data, c.Before) {
				return fmt.Errorf("%s %w", c.Path, errChanged)
			}
			return nil
		}
		if c.Delete {
			if err := unchanged(); err != nil {
				return err
			}
			if err := remove(c.Path); err != nil {
				return err
			}
		} else {
			missing := missingDirs(c.Path)
			for _, dir := range slices.Backward(missing) {
				if err := os.Mkdir(dir, 0o700); err == nil {
					made = append(made, dir)
				} else if !errors.Is(err, fs.ErrExist) {
					return err
				}
			}
			if err := write(c.Path, c.After, c.Mode, unchanged); err != nil {
				return err
			}
		}
		done++
	}
	prune(p.prune)
	return nil
}

// prune removes the folders that are empty, deepest first.
func prune(dirs []string) {
	dirs = slices.Clone(dirs)
	slices.SortFunc(dirs, func(a, b string) int { return len(b) - len(a) })
	for _, d := range dirs {
		if fi, err := os.Lstat(d); err == nil && fi.IsDir() {
			_ = os.Remove(d) // fails when something else is in it
		}
	}
}

// resolve follows a symlink to the file it names, which need not exist.
func resolve(path string) (string, error) {
	for range 40 {
		fi, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) || err == nil && fi.Mode()&fs.ModeSymlink == 0 {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = target
	}
	return "", fmt.Errorf("%s has too many links", path)
}

// missingDirs lists the folders that must be made for path, deepest first.
func missingDirs(path string) []string {
	real, err := resolve(path)
	if err != nil {
		return nil
	}
	var out []string
	for dir := filepath.Dir(real); ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) || filepath.Dir(dir) == dir {
			return out
		}
		out = append(out, dir)
	}
}

func remove(path string) error {
	real, err := resolve(path)
	if err != nil {
		return err
	}
	return os.Remove(real)
}

// write replaces the file in one step. check runs just before the rename.
func write(path string, data []byte, mode fs.FileMode, check func() error) error {
	real, err := resolve(path)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(real), ".bonito-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = os.Chmod(f.Name(), mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && check != nil {
		err = check()
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), real)
}
