package mount

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// A client can have writes that have not reached the NFS server yet. The
// journal cannot say whether that happened. Keep one empty file per writable
// attachment. A process exit releases its lock but leaves the file behind.
// Each attachment has its own name: Close releases the journal lock before
// cleanup, and must never clear a later mount's warning.
func markSession(state string) (*os.File, error) {
	path := filepath.Join(state, "check-save-"+strings.ToLower(rand.Text()[:12]))
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR|syscall.O_EXLOCK|syscall.O_NONBLOCK, 0o600)
}

var reviewID = regexp.MustCompile(`^[a-z2-7]{12}$`)

// Interrupted lists the warnings that can be reviewed, even while another
// mount is running. Reading status must not create or update any files.
func Interrupted(state string) ([]string, error) {
	entries, err := os.ReadDir(state)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, entry := range entries {
		id, ok := strings.CutPrefix(entry.Name(), "check-save-")
		if !ok {
			continue
		}
		if !reviewID.MatchString(id) || !entry.Type().IsRegular() {
			err = errors.New("invalid mount session marker")
			continue
		}
		stale, check := stoppedSession(filepath.Join(state, entry.Name()), nil)
		if check != nil {
			err = check
			continue
		}
		if stale {
			ids = append(ids, id)
		}
	}
	return ids, err
}

func stoppedSession(path string, review func() error) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_SHLOCK|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil // removed on clean exit, or still running
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	links := info.Sys().(*syscall.Stat_t).Nlink
	if links == 0 {
		return false, nil
	}
	if !info.Mode().IsRegular() || info.Size() != 0 || links != 1 {
		return false, errors.New("invalid mount session marker")
	}
	if review != nil {
		return true, review()
	}
	return true, nil
}

// FindReview returns an action for one stopped session so the caller can
// check for ambiguous IDs before changing anything. It never touches the
// current session or any later one, even for the same folder.
func FindReview(state, id string, undo bool) (func() error, error) {
	if !reviewID.MatchString(id) {
		return nil, nil
	}
	from, to := filepath.Join(state, "check-save-"+id), filepath.Join(state, "reviewed-save-"+id)
	if undo {
		from, to = to, from
	}
	if ok, err := stoppedSession(from, nil); err != nil || !ok {
		return nil, err
	}
	return func() error {
		// Other folders were checked since the first lookup. Keep the marker
		// locked from the final check through the exclusive rename.
		ok, err := stoppedSession(from, func() error { return unix.RenamexNp(from, to, unix.RENAME_EXCL) })
		if err == nil && !ok {
			return errors.New("This warning is no longer available. Run bonito status to check.")
		}
		return err
	}, nil
}
