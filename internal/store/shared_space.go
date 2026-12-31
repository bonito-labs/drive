package store

import (
	"context"
	"crypto/md5"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/remote"
)

// cacheKey is the setting of this computer for how many bytes of large files it keeps.
const cacheKey = "cache"

// Space is what shared data takes on the disk of this computer.
type Space struct {
	Database int64 `json:"database"` // all names, versions and small files, and the search index
	Kept     int64 `json:"kept"`     // large files that were used lately
	Most     int64 `json:"most"`     // that Kept may be
	Earlier  int64 `json:"earlier"`  // large files from before the data was shared, which Most does not limit
}

func notShared() error {
	return api.Errorf(api.CodeInvalid, "This computer does not share its drives through cloud storage, so all of its files are only here.")
}

// Space measures it.
func (s *Store) Space(ctx context.Context) (Space, error) {
	var out Space
	b := s.shared()
	if b == nil || b.cache == nil {
		return out, notShared()
	}
	b.cache.mu.Lock()
	out.Kept, out.Most = b.cache.total, b.cache.limit
	b.cache.mu.Unlock()
	if err := b.own.List(ctx, func(_ string, size int64) error { out.Earlier += size; return nil }); err != nil {
		return out, err
	}
	err := filepath.WalkDir(s.dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == s.dir {
			return nil // it may be gone since
		}
		top := filepath.Dir(name) == s.dir
		if d.IsDir() {
			if top && d.Name() != "index" {
				return filepath.SkipDir
			}
			return ctx.Err()
		}
		if top && !strings.Contains(d.Name(), ".db") {
			return nil
		}
		if info, err := d.Info(); err == nil {
			out.Database += info.Size()
		}
		return nil
	})
	return out, err
}

// KeepAtMost limits the large files that stay on this computer. Those from before
// the data was shared go, each once the storage is known to have the same content.
func (s *Store) KeepAtMost(ctx context.Context, bytes int64) error {
	b := s.shared()
	if b == nil || b.cache == nil {
		return notShared()
	}
	if err := s.changeLocal(func(all map[string]string) { all[cacheKey] = strconv.FormatInt(bytes, 10) }); err != nil {
		return s.fault(err)
	}
	b.cache.mu.Lock()
	b.cache.limit = bytes
	b.cache.mu.Unlock()
	b.cache.trim()

	earlier := map[string]int64{}
	if err := b.own.List(ctx, func(hash string, size int64) error { earlier[hash] = size; return nil }); err != nil || len(earlier) == 0 {
		return s.fault(err)
	}
	there, err := b.objectsOf(ctx, earlier)
	if err != nil {
		return s.fault(err)
	}
	for hash := range earlier {
		o, ok := there[hash]
		if ok {
			if ok, err = b.proven(ctx, hash, o); err != nil {
				return s.fault(err)
			}
		}
		if !ok { // it stays, and may go the next time
			err = b.sendAgain(ctx, hash, o.Name)
		} else if _, err = b.own.remove(ctx, hash); sharingViolation(err) {
			err = nil
		}
		if err != nil {
			return s.fault(err)
		}
	}
	return nil
}

// proven reports whether an object is this block. The storage may have told the
// hash of what it got. Otherwise only reading all of it tells.
func (b *sharedBlocks) proven(ctx context.Context, hash string, o remote.Object) (bool, error) {
	if o.MD5 != "" {
		data, err := os.ReadFile(b.own.file(hash))
		if err == nil && api.HashBlock(data) == hash && int64(len(data)) == o.Size && fmt.Sprintf("%x", md5.Sum(data)) == o.MD5 {
			return true, nil
		}
	}
	_, err := b.at(ctx, o.Name, hash)
	if ctx.Err() != nil || errors.Is(err, errBucket) {
		return false, err
	}
	return err == nil, nil
}

// keptLimit is what KeepAtMost set, or 0.
func (s *Store) keptLimit() int64 {
	all, _ := s.readLocal()
	n, _ := strconv.ParseInt(all[cacheKey], 10, 64)
	return max(n, 0)
}

// BucketOf is the bucket of its own that the data in a folder has, or "". It
// does not ask the bucket, and the folder may be in use.
func BucketOf(ctx context.Context, dir string) (string, error) { return settingIn(ctx, dir, "bucket") }

func settingIn(ctx context.Context, dir, key string) (string, error) {
	return valueIn(ctx, dir, `SELECT value FROM meta WHERE key = ?`, key)
}

// HasDrive reports whether the data in a folder has a drive, also when it was deleted.
func HasDrive(ctx context.Context, dir, id string) (bool, error) {
	found, err := valueIn(ctx, dir, `SELECT id FROM drives WHERE id = ?`, id)
	return found != "", err
}

func valueIn(ctx context.Context, dir, query, arg string) (value string, err error) {
	name := filepath.Join(dir, databaseFile)
	if _, err := os.Stat(name); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	db, err := sql.Open("sqlite", poolURL(name))
	if err != nil {
		return "", err
	}
	defer db.Close()
	err = db.QueryRowContext(ctx, query, arg).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return value, err
}
