package config

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A lock older than staleAfter was left by a process that died. That is how to
// tell for one that an earlier Bonito or another computer made. This one also
// holds a lock of the system on heldFile, which ends with the process.
const heldFile = "config.held"

var (
	staleAfter = 10 * time.Second
	lockWait   = 15 * time.Second
)

// Update loads the saved config, lets change edit it and saves it, while no
// other Update runs. The environment is not applied. change must be quick: it
// must not wait for a person or a server.
func Update(getenv func(string) string, change func(*Config) error) error {
	dir, err := Folder(getenv)
	if err != nil {
		return err
	}
	if err := makeFolder(dir); err != nil {
		return err
	}
	unlock, err := lock(filepath.Join(dir, "config.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	c, err := read(dir)
	if err != nil {
		return err
	}
	if err := change(c); err != nil {
		return err
	}
	return c.Save()
}

func lock(path string) (unlock func(), err error) {
	host, _ := os.Hostname()
	mark := "held on " + host + " "
	owner := rand.Text()
	deadline := time.Now().Add(lockWait)
	held, err := os.OpenFile(filepath.Join(filepath.Dir(path), heldFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		busy, err := hold(held)
		if err == nil {
			owner = mark + owner
			break
		}
		if !busy { // some disks have no such locks
			mark = ""
			break
		}
		if time.Now().After(deadline) {
			held.Close()
			return nil, errors.New("Another bonito is saving the config. Try again.")
		}
		time.Sleep(10 * time.Millisecond)
	}
	left := func() bool {
		data, err := os.ReadFile(path)
		return mark != "" && err == nil && strings.HasPrefix(string(data), mark)
	}
	for {
		err := create(path, owner)
		if err == nil {
			return func() {
				// Someone may have judged this lock stale and taken it over.
				if data, err := os.ReadFile(path); err == nil && string(data) == owner {
					os.Remove(path)
				}
				held.Close()
			}, nil
		}
		// Windows refuses permission while a deleted file is still closing.
		if !errors.Is(err, fs.ErrExist) && !errors.Is(err, fs.ErrPermission) {
			held.Close()
			return nil, err
		}
		if time.Now().After(deadline) {
			held.Close()
			return nil, fmt.Errorf("Another bonito is saving the config. Try again. If none is running, delete %s.", path)
		}
		breakStale(path, left)
		time.Sleep(10 * time.Millisecond)
	}
}

func create(path, content string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	return errors.Join(err, f.Close())
}

// breakStale removes an abandoned lock. A second lock lets only one waiter do
// it, so that none removes the lock another has just taken. left knows more
// than its age does.
func breakStale(path string, left func() bool) {
	if !stale(path) && !left() {
		return
	}
	breaker := path + ".break"
	if create(breaker, "") != nil {
		if stale(breaker) {
			os.Remove(breaker)
		}
		return
	}
	defer os.Remove(breaker)
	if stale(path) || left() {
		os.Remove(path)
	}
}

func stale(path string) bool {
	info, err := os.Stat(path)
	return err == nil && time.Since(info.ModTime()) > staleAfter
}
