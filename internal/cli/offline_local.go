package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/bonito-labs/drive/internal/api"
)

// Walk actual directory entries. Opening expected paths directly would let a
// case change or a Windows short name disguise a missing file. Receipt paths
// are lookup keys only, never instructions for which files to open.
func compareOfflineLocal(ctx context.Context, folder string, r offlineReceipt) ([]offlineRow, error) {
	abs, err := offlineFolder(folder)
	if err != nil {
		return nil, err
	}
	parent, err := os.OpenRoot(filepath.Dir(abs))
	if err != nil {
		return nil, err
	}
	defer parent.Close()

	s := offlineScan{ctx: ctx, rows: make(map[string]*offlineRow, len(r.Entries))}
	for _, e := range r.Entries {
		s.rows[e.Local] = &offlineRow{offlineEntry: e, LocalStatus: "missing"}
	}
	top := s.rows["."]
	if top == nil {
		// A whole-drive export has no receipt row for the drive itself.
		top = &offlineRow{offlineEntry: offlineEntry{Local: ".", Kind: api.Folder}}
	}
	if err := s.visit(parent, filepath.Base(abs), top); err != nil {
		return nil, fmt.Errorf("cannot check offline folder %s: %w", oneLine(folder), err)
	}
	rows := make([]offlineRow, 0, len(s.rows))
	for _, p := range slices.Sorted(maps.Keys(s.rows)) {
		row := s.rows[p]
		// Parents precede their children. A blocked subtree gives no
		// evidence that the files inside it went missing.
		if dir := s.rows[path.Dir(p)]; dir != nil && dir.LocalStatus == "unreadable" {
			row.LocalStatus, row.LocalCID, row.Problem = "unreadable", "", "Could not check the containing folder."
		}
		rows = append(rows, *row)
	}
	return rows, ctx.Err()
}

type offlineScan struct {
	ctx  context.Context
	rows map[string]*offlineRow
	buf  []byte // shared across files, at most one Bonito block
}

func (s *offlineScan) visit(parent *os.Root, name string, row *offlineRow) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if unopenable(name) {
		return errors.New(unopenableName)
	}
	before, err := parent.Lstat(name)
	if err != nil {
		return err
	}
	if !offlinePlain(before) {
		return errors.New("Skipped a link, reparse point or special file.")
	}
	kind := api.File
	if before.IsDir() {
		kind = api.Folder
	} else if row.Local == "." {
		return errors.New("Expected a folder.")
	}
	switch {
	case row.LocalStatus == "extra":
		row.Kind = kind
	case row.Kind != kind:
		row.LocalStatus, row.Problem = "changed", fmt.Sprintf("Expected a %s, found a %s.", row.Kind, kind)
	default:
		row.LocalStatus = "matched"
	}

	if before.IsDir() {
		dir, err := parent.OpenRoot(name)
		if err != nil {
			return err
		}
		defer dir.Close()
		opened, err := dir.Stat(".")
		if err != nil {
			return err
		}
		if err := offlineSameInfo(before, opened); err != nil {
			return err
		}
		children, err := fs.ReadDir(dir.FS(), ".")
		if err != nil {
			return err
		}
		for _, child := range children {
			local := path.Join(row.Local, child.Name())
			next := s.rows[local]
			if next == nil {
				next = &offlineRow{offlineEntry: offlineEntry{Local: local, Kind: api.File}, LocalStatus: "extra"}
				if child.IsDir() {
					next.Kind = api.Folder
				}
				s.rows[local] = next
			}
			if err := s.visit(dir, child.Name(), next); err != nil {
				if s.ctx.Err() != nil {
					return s.ctx.Err()
				}
				next.LocalStatus, next.LocalCID, next.Problem = "unreadable", "", oneLine(err.Error())
			}
		}
	} else if row.LocalStatus == "matched" {
		cid, err := s.hashFile(parent, name, before)
		if err != nil {
			return err
		}
		row.LocalCID = cid
		if cid != row.CID || before.Size() != row.Size {
			row.LocalStatus = "changed"
		}
	}
	after, err := parent.Lstat(name)
	if err != nil {
		return err
	}
	return offlineSameInfo(before, after)
}

// Only compare timestamps within this check. A timestamp alone cannot prove
// that a file still contains the original bytes.
func offlineSameInfo(before, after os.FileInfo) error {
	if !offlinePlain(after) || !os.SameFile(before, after) ||
		before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return errors.New("Changed during the check. Close the editor and try again.")
	}
	return nil
}

func (s *offlineScan) hashFile(parent *os.Root, name string, before os.FileInfo) (string, error) {
	f, err := parent.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return "", err
	}
	if err := offlineSameInfo(before, opened); err != nil {
		return "", err
	}
	var blocks []string
	for left := before.Size(); left > 0; {
		if err := s.ctx.Err(); err != nil {
			return "", err
		}
		n := min(left, api.BlockSize)
		if int64(len(s.buf)) < n {
			// Avoid reallocating for each file in a run of increasing sizes.
			s.buf = make([]byte, min(api.BlockSize, max(n, 2*int64(len(s.buf)))))
		}
		if _, err := io.ReadFull(f, s.buf[:n]); err != nil {
			return "", err
		}
		blocks = append(blocks, api.HashBlock(s.buf[:n]))
		left -= n
	}
	return api.ContentID(before.Size(), blocks), nil
}
