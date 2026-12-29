package store

import (
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/bonito-labs/drive/internal/api"
)

// The reserve is a few files that keep some of the disk for the database. Another
// program can fill the disk to the last byte, and SQLite has to write before it
// can open or delete anything. One of them goes whenever that failed. A full APFS
// refuses to make a file shorter but not to remove one.
const (
	reserveFolder = "reserve"
	reserveFiles  = 4
	reserveStep   = 16 << 20
	reserveEvery  = 10 * time.Second
)

const diskFull = "The server's disk is full. Free some space there, then try again."

// outOfSpace reports whether an error says that the disk is full. SQLite has a
// code of its own for the memory that its connections share, which is a file too.
func outOfSpace(err error) bool {
	var broken *sqlite.Error
	return noSpace(err) || errors.As(err, &broken) && (broken.Code()&0xff == sqlite3.SQLITE_FULL || broken.Code() == sqlite3.SQLITE_IOERR_SHMSIZE)
}

func isDiskFull(err error) bool {
	var refusal *api.Error
	return errors.As(err, &refusal) && refusal.Message == diskFull
}

// giveRoom gives a step of the reserve to the database, if any is left.
func giveRoom(dir string) bool {
	free, _, _ := diskSpace(dir)
	for i := range reserveFiles {
		if os.Remove(reserveName(dir, i)) != nil {
			continue
		}
		// APFS needs a moment until others can use the room.
		for late := time.Now().Add(time.Second); time.Now().Before(late); time.Sleep(5 * time.Millisecond) {
			if now, _, err := diskSpace(dir); err != nil || now > free {
				break
			}
		}
		return true
	}
	return false
}

func reserveName(dir string, i int) string {
	return filepath.Join(dir, reserveFolder, strconv.Itoa(i))
}

// opening runs open, and again with a step of the reserve while a full disk may
// be why it failed. SQLite has many codes for that when it opens a database.
func opening(dir string, open func() (*Store, error)) (*Store, error) {
	nearly := func() bool {
		free, _, err := diskSpace(dir)
		return err == nil && free < reserveStep
	}
	if nearly() { // starting also writes a few small files
		giveRoom(dir)
	}
	for {
		s, err := open()
		var broken *sqlite.Error
		full := outOfSpace(err) || errors.As(err, &broken) && broken.Code()&0xff == sqlite3.SQLITE_IOERR && nearly()
		if full && giveRoom(dir) {
			continue
		}
		if full {
			err = fmt.Errorf("the disk that holds %s is full. Free a few megabytes there, then try again: %w", dir, err)
		}
		return s, err
	}
}

// keepReserve fills the reserve while there is more room than new content needs.
func (s *Store) keepReserve() {
	tick := time.NewTicker(reserveEvery)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
		case <-s.closing:
			return
		}
		if err := fillReserve(s.dir); err != nil && !outOfSpace(err) {
			s.log.Error("keeping room for a full disk failed", "error", err)
		}
	}
}

func fillReserve(dir string) error {
	if err := os.MkdirAll(filepath.Join(dir, reserveFolder), 0o700); err != nil {
		return err
	}
	for i := range reserveFiles {
		free, size, err := diskSpace(dir)
		if err != nil {
			return err
		}
		step := min(reserveStep, lowSpace(size)/reserveFiles)
		if _, err := os.Stat(reserveName(dir, i)); err == nil || free < lowSpace(size)+step {
			continue
		}
		if err := writeReserve(reserveName(dir, i), int64(step)); err != nil {
			return errors.Join(err, os.Remove(reserveName(dir, i)))
		}
	}
	return nil
}

func writeReserve(name string, size int64) error {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	// A file system that compresses would keep no room for zeros.
	_, err = io.CopyN(f, rand.NewChaCha8([32]byte{}), size)
	return errors.Join(err, f.Close())
}
