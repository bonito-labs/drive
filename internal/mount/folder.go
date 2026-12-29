package mount

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/bonito-labs/drive/internal/mount/points"
)

// Folders of macOS and Linux that must stay as they are, with all inside them.
var systemTrees = []string{
	"/bin", "/boot", "/cores", "/dev", "/etc", "/lib", "/lib32", "/lib64", "/Library", "/private/etc",
	"/proc", "/sbin", "/sys", "/System", "/usr",
}

// And those where other folders inside are fine.
var systemFolders = []string{
	"/", "/Applications", "/home", "/media", "/Network", "/opt", "/private", "/private/tmp", "/private/var", "/root",
	"/run", "/run/user", "/srv", "/tmp", "/Users", "/usr/local", "/var", "/Volumes",
}

// Allowed says why a drive cannot be shown in dir because of what that folder
// is. It changes nothing and asks no mount.
func Allowed(dir string) error {
	home, _ := os.UserHomeDir()
	if err := allowed(filepath.Clean(dir), dir, home); err != nil {
		return err
	}
	if err := apart(dir, filepath.Clean(dir)); err != nil {
		return err
	}
	if err := allowed(real(dir), dir, home); err != nil {
		return err
	}
	return apart(dir, real(dir))
}

// apart keeps a drive out of the mounts of others and from inside one of ours.
func apart(dir, at string) error {
	if p, in, err := points.Around(at); err != nil {
		return err
	} else if in {
		return fmt.Errorf("%s is inside %s, where a drive is mounted, so choose another folder.", dir, p.Dir)
	}
	if p, on, err := points.On(at); err != nil {
		return err
	} else if on && !p.Ours {
		return taken(dir)
	}
	return nil
}

func taken(dir string) error {
	return fmt.Errorf("Something is already mounted on %s, so choose another folder or eject it first.", dir)
}

func allowed(at, dir, home string) error {
	in := func(tree string) bool { return within(at, tree) }
	switch {
	case home != "" && (points.SameDir(at, home) || points.SameDir(at, real(home))):
		return fmt.Errorf("%s is your home folder, so choose a folder inside it.", dir)
	case slices.ContainsFunc(systemFolders, func(f string) bool { return points.SameDir(at, f) }),
		slices.ContainsFunc(systemTrees, in) && !in("/usr/local"):
		return fmt.Errorf("%s belongs to the system, so choose another folder.", dir)
	case home != "" && (within(home, at) || within(real(home), at)):
		return fmt.Errorf("%s holds your home folder, so choose another folder.", dir)
	}
	return nil
}

// free is Allowed, and says also when a drive is mounted on dir already. Only
// who holds the private folder can ask: another process may be about to mount.
func free(dir string) error {
	if err := Allowed(dir); err != nil {
		return err
	}
	for _, at := range []string{dir, real(dir)} {
		if _, on, err := points.On(at); err != nil {
			return err
		} else if on {
			return taken(dir)
		}
	}
	return nil
}

func within(dir, tree string) bool {
	return points.SameDir(dir, tree) ||
		len(dir) > len(tree) && dir[len(tree)] == filepath.Separator && points.SameDir(dir[:len(tree)], tree)
}

// real follows the links in a path of which the end may not exist yet. It does
// not look into a mount.
func real(dir string) string {
	if _, on, err := points.On(dir); on || err != nil {
		return points.Real(dir)
	}
	to, err := filepath.EvalSymlinks(dir)
	if err == nil {
		return to
	}
	up := filepath.Dir(dir)
	if up == dir || !errors.Is(err, fs.ErrNotExist) {
		return filepath.Clean(dir)
	}
	return filepath.Join(real(up), filepath.Base(dir))
}
