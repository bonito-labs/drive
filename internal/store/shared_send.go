package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/remote"
)

// sentFile lists the large blocks that went to the shared storage before the
// data is shared, so that sending can go on after a stop. Its first line names
// the storage, and each other line has a hash and the name of the object. The
// first round takes them into the database.
const sentFile = "sending"

// readSent returns nothing for a file about another storage.
func (s *Store) readSent() (map[string]string, error) {
	sent := map[string]string{}
	data, err := os.ReadFile(filepath.Join(s.dir, sentFile))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return sent, err
	}
	lines := strings.Split(string(data), "\n")
	if lines[0] != s.sh.log.ID() {
		return sent, nil
	}
	for _, line := range lines[1 : len(lines)-1] { // the last one is empty or cut off
		hash, name, _ := strings.Cut(line, " ")
		if of, _, ok := parseBlockName(name); ok && of == hash {
			sent[hash] = name
		}
	}
	return sent, nil
}

// sendBlocks puts every large block of the data here into the shared storage.
func (s *Store) sendBlocks(ctx context.Context, q *conn, from Blobs) error {
	objects := s.sh.log.Objects()
	sent, err := s.readSent()
	if err != nil {
		return err
	}
	if len(sent) > 0 {
		there := map[string]bool{}
		if err := objects.List(ctx, blockFolder, "", func(o remote.Object) error {
			there[o.Name] = true
			return nil
		}); err != nil {
			return err
		}
		for hash, name := range sent {
			if !there[name] {
				delete(sent, hash)
			}
		}
	}
	var text bytes.Buffer
	fmt.Fprintln(&text, s.sh.log.ID())
	for hash, name := range sent {
		fmt.Fprintln(&text, hash, name)
	}
	name := filepath.Join(s.dir, sentFile)
	if err := errors.Join(os.WriteFile(name+".new", text.Bytes(), 0o600), os.Rename(name+".new", name)); err != nil {
		return err
	}
	list, err := os.OpenFile(name, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer list.Close()

	type one struct {
		hash string
		used bool
	}
	var missing []one
	total := 0
	if err := q.each(`SELECT lower(hex(hash)), EXISTS (SELECT 1 FROM uses u WHERE u.block = b.n) FROM blocks b WHERE size > ? AND NOT EXISTS (SELECT 1 FROM lost l WHERE l.hash = b.hash)`, []any{api.MaxInline}, func(rows *sql.Rows) (bool, error) {
		var b one
		err := rows.Scan(&b.hash, &b.used)
		if total++; sent[b.hash] == "" {
			missing = append(missing, b)
		}
		return true, err
	}); err != nil {
		return err
	}
	var mu sync.Mutex
	done := total - len(missing)
	group, inner := errgroup.WithContext(ctx)
	group.SetLimit(4)
	for _, b := range missing {
		group.Go(func() error {
			if inner.Err() != nil {
				return inner.Err()
			}
			data, err := large(inner, from, b.hash)
			if err != nil {
				if !b.used && inner.Err() == nil && !errors.Is(err, errBucket) {
					return nil // the first round says that it is lost
				}
				return fmt.Errorf("cannot read a part of a file, so nothing is shared yet. Run bonito admin verify: %w", err)
			}
			name := newBlockName(b.hash, 0)
			if err := objects.Put(inner, name, data); err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			done++
			_, err = fmt.Fprintln(list, b.hash, name)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		if inner.Err() != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
		return fmt.Errorf("%d of %d parts of large files are in the shared storage so far, and connecting again goes on from there: %w", done, total, err)
	}
	return flush(list)
}

// nameSent records in the first round where the blocks are. It refuses to begin
// when one that a file uses is not there.
func (s *Store) nameSent(q *conn) error {
	sent, err := s.readSent()
	if err != nil {
		return err
	}
	type one struct {
		n    int64
		hash string
		used bool
	}
	var all []one
	if err := q.each(`SELECT n, lower(hex(hash)), EXISTS (SELECT 1 FROM uses u WHERE u.block = b.n) FROM blocks b WHERE size > ? AND NOT EXISTS (SELECT 1 FROM lost l WHERE l.hash = b.hash) ORDER BY n`, []any{api.MaxInline}, func(rows *sql.Rows) (bool, error) {
		var b one
		err := rows.Scan(&b.n, &b.hash, &b.used)
		all = append(all, b)
		return true, err
	}); err != nil {
		return err
	}
	for _, b := range all {
		var err error
		switch name := sent[b.hash]; {
		case name != "":
			err = q.exec(`INSERT INTO named (block, name) VALUES (?, ?)`, b.n, name)
		case b.used:
			err = errNotSent
		default:
			err = q.exec(`INSERT INTO lost (hash) VALUES (?)`, raw(b.hash))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

var errNotSent = errors.New("not all parts of large files are in the shared storage yet, so nothing is shared. Connect again to go on")
