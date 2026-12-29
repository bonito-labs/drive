package blocks

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/mount/readonly"
)

// Verifier checks a closed cache without opening it for use. Open would
// remove unfinished writes, recreate a broken pack and enforce the size limit.
// The caller holds the mount lock throughout and uses one verifier per check.
type Verifier struct {
	Dir  string
	pack *sql.DB
	seen map[Block]bool
	buf  []byte
}

func (v *Verifier) Close() error {
	if v.pack != nil {
		return v.pack.Close()
	}
	return nil
}

// Verify checks the exact length and hash on disk. Remember only a bounded
// number of results, never the payloads or the manifest containing a hash.
func (v *Verifier) Verify(ctx context.Context, b Block) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !api.ValidHash(b.Hash) || b.Size <= 0 || b.Size > api.BlockSize {
		return false, errors.New("Invalid block in saved manifest.")
	}
	if ok, seen := v.seen[b]; seen {
		return ok, nil
	}
	ok, err := v.verify(ctx, b)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, sql.ErrNoRows) {
		ok, err = false, nil
	}
	if err == nil {
		if v.seen == nil || len(v.seen) >= 16384 {
			v.seen = make(map[Block]bool)
		}
		b.Hash = strings.Clone(b.Hash)
		v.seen[b] = ok
	}
	return ok, err
}

func (v *Verifier) verify(ctx context.Context, b Block) (bool, error) {
	if b.Size <= packed {
		if v.pack == nil {
			db, err := readonly.Database(filepath.Join(v.Dir, packFile))
			if err != nil {
				return false, err
			}
			v.pack = db
		}
		var data []byte
		err := v.pack.QueryRowContext(ctx, `SELECT blocks.data FROM names JOIN blocks USING (n)
			WHERE names.hash = ? AND names.size = ? AND length(blocks.data) = ?`, key(b.Hash), b.Size, b.Size).Scan(&data)
		return err == nil && int64(len(data)) == b.Size && api.HashBlock(data) == b.Hash, err
	}
	f, err := readonly.File(filepath.Join(v.Dir, b.Hash[:2]), b.Hash)
	if err != nil {
		return false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() != b.Size {
		return false, err
	}
	return v.VerifyAt(f, 0, b)
}

// VerifyAt checks a block in a local file. These bytes can differ from a
// cached copy of the very same block, even when the file size still agrees.
func (v *Verifier) VerifyAt(f *os.File, off int64, b Block) (bool, error) {
	if b.Size <= 0 || b.Size > api.BlockSize {
		return false, errors.New("Invalid local block size.")
	}
	if v.buf == nil {
		v.buf = make([]byte, api.BlockSize)
	}
	buf := v.buf[:b.Size]
	if _, err := f.ReadAt(buf, off); err != nil {
		return false, err
	}
	return api.HashBlock(buf) == b.Hash, nil
}
