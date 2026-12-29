package mount

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// below is the folder under a mount, as the private folder remembers it. Nobody
// can write to it while the drive is not there, also after a crash or a restart
// of the computer: files saved into it would never reach the drive.
type below struct {
	ID   string      `json:"id"` // the mount, for find
	Dir  string      `json:"dir"`
	Mode fs.FileMode `json:"mode"`
	Made bool        `json:"made,omitempty"` // it did not exist before
}

const mountedFile = "mounted"

// kept is the part of a mode that chmod sets.
const kept = fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky

func readBelow(state string) (below, error) {
	var b below
	data, err := os.ReadFile(filepath.Join(state, mountedFile))
	if errors.Is(err, fs.ErrNotExist) {
		return b, nil
	} else if err != nil {
		return b, err
	}
	return b, json.Unmarshal(data, &b)
}

// close makes the folder read-only. The folder was opened before the mount hid it.
func (b *below) close(folder *os.File, state string) error {
	info, err := folder.Stat()
	if err != nil {
		return err
	}
	b.Mode = info.Mode() & kept
	data, err := json.Marshal(b)
	if err == nil {
		err = os.WriteFile(filepath.Join(state, mountedFile), data, 0o600)
	}
	if err != nil {
		return err
	}
	return folder.Chmod(b.Mode &^ 0o222)
}

// open gives the folder back as it was, or removes it when it was made for the mount.
func (b *below) open(state string) error {
	if b.Dir != "" {
		if on, err := Mounted(b.Dir); err != nil || on {
			return err
		}
		info, err := os.Lstat(b.Dir)
		if err == nil && info.IsDir() {
			if info.Mode()&kept == b.Mode&^0o222 {
				err = os.Chmod(b.Dir, b.Mode)
			}
			if b.Made {
				os.Remove(b.Dir)
			}
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return os.Remove(filepath.Join(state, mountedFile))
}
