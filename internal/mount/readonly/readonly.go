// Package readonly opens files of a closed mount under its state lock.
package readonly

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

// Check refuses links and special files, including pipes that could block a check.
func Check(path string, kind fs.FileMode) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode().Type() != kind {
		return fmt.Errorf("Unexpected file type at %s.", path)
	}
	return nil
}

// File opens a single regular file in a known state subdirectory.
func File(dir, name string) (*os.File, error) {
	if !filepath.IsLocal(name) || filepath.Base(name) != name || name == "." {
		return nil, errors.New("Invalid local file name in mount state.")
	}
	if err := Check(dir, fs.ModeDir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, name)
	if err := Check(path, 0); err != nil {
		return nil, err
	}
	return os.Open(path)
}

// Database never creates a database, side files or recovery state. Immutable
// SQLite ignores the WAL, so refuse anything that could need recovery first.
func Database(path string) (*sql.DB, error) {
	for _, suffix := range []string{"-wal", "-journal", "-shm"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, fs.ErrNotExist) {
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("Cannot verify %s with recovery files present.", filepath.Base(path))
		}
	}
	if err := Check(path, 0); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", OmitHost: true, Path: filepath.ToSlash(path)}
	db, err := sql.Open("sqlite", u.String()+"?mode=ro&immutable=1&_pragma=query_only(1)&_pragma=trusted_schema(0)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}
