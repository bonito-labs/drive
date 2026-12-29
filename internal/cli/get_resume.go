package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

// A part is a previous download with a short identifying trailer. It is
// never a destination for writes or a source for the final hard link.
type getPart struct {
	root                *os.Root
	dest, name, trailer string
	drive               string // quoted --drive argument for a retry
	entry               api.Entry
	old                 fs.FileInfo
}

func (p *getPart) path() string { return filepath.Join(filepath.Dir(p.dest), p.name) }

func getPartName(dest string) string {
	return ".bonito-get-" + api.HashBlock([]byte(filepath.Base(dest)))[:24] + ".part"
}

// Bind progress to a drive generation and exact revision. Paths can be
// reused by other files, including one with the same revision number.
func getPin(ctx context.Context, d api.Drive, m api.Manifest) (trailer, driveID string, err error) {
	e := m.Entry
	if e.ID == "" || e.Rev <= 0 || !api.ValidHash(e.CID) || e.CID != api.ContentID(e.Size, m.Blocks) {
		return "", "", api.Errorf(api.CodeInternal, "The drive returned an incomplete or inconsistent file revision.")
	}
	info, err := d.Info(ctx)
	if err != nil {
		return "", "", err
	}
	if info.ID == "" || info.Epoch == "" {
		return "", "", api.Errorf(api.CodeInternal, "The drive did not identify this generation. Try again without --resume.")
	}
	key := fmt.Sprintf("%q %q %q %d %d %t %s", info.ID, info.Epoch, e.ID, e.Rev, e.Size, e.Exec, e.CID)
	return "\nbonito-get-v1 " + api.HashBlock([]byte(key)) + "\n", info.ID, nil
}

func (c *fileCall) resumeGet(ctx context.Context, d api.Drive, m api.Manifest, root *os.Root, dest string, f *os.File) (*getPart, error) {
	pin, driveID, err := getPin(ctx, d, m)
	if err != nil {
		return nil, err
	}
	p := &getPart{root: root, dest: dest, name: getPartName(dest), trailer: pin, entry: m.Entry}
	// The saved default or the drive name can change during the download.
	p.drive = cmp.Or(c.takeBackDrive(driveID), recoveryArg(driveID), `"<server/drive ID>"`)
	missing, w, err := p.reuse(ctx, m, f)
	if err != nil {
		return nil, err // Do not replace a part if the local scan was interrupted.
	}
	return p, client.Download(ctx, d, missing, w)
}

// Check access after syncing the new file, even on a fully local retry.
// A block may still be readable through another file after this one moves.
func (p *getPart) confirm(ctx context.Context, d api.Drive) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	again, err := d.Manifest(ctx, p.entry.ID, p.entry.Rev)
	if err != nil {
		return err
	}
	now, _, err := getPin(ctx, d, again)
	if err != nil {
		return err
	}
	if now != p.trailer {
		return api.Errorf(api.CodeStale, "The drive or file revision changed during the download.")
	}
	return ctx.Err()
}

// Keep the normal verifier and parallel transfer for the missing blocks.
// Removing complete blocks preserves alignment and leaves a short tail last.
type getOffsets struct {
	file    *os.File
	offsets []int64
}

func (w getOffsets) WriteAt(data []byte, off int64) (int, error) {
	return w.file.WriteAt(data, w.offsets[off/api.BlockSize]+off%api.BlockSize)
}

func (p *getPart) reuse(ctx context.Context, m api.Manifest, f *os.File) (api.Manifest, io.WriterAt, error) {
	old, err := p.root.Lstat(p.name)
	if errors.Is(err, fs.ErrNotExist) {
		return m, f, nil
	}
	if err != nil {
		return m, nil, err
	}
	stale := api.Errorf(api.CodeStale, "%s is not a partial download of this revision. Use the original file id and rev or choose a different local name.", oneLine(p.path()))
	end := old.Size() - int64(len(p.trailer))
	if !old.Mode().IsRegular() || end < 0 || end > m.Entry.Size {
		return m, nil, stale
	}
	src, err := p.root.Open(p.name)
	if err != nil {
		return m, nil, err
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil || !os.SameFile(old, info) {
		return m, nil, stale
	}
	tag := make([]byte, len(p.trailer))
	if _, err := src.ReadAt(tag, end); err != nil || string(tag) != p.trailer {
		return m, nil, stale
	}
	p.old = old
	return reuseGetBlocks(ctx, m, src, end, f)
}

func reuseGetBlocks(ctx context.Context, m api.Manifest, src *os.File, end int64, f *os.File) (api.Manifest, io.WriterAt, error) {
	// Any intact occurrence can supply a repeated block. Link the saved
	// offsets by hash, using index plus one so zero means no candidate.
	at := make(map[string]int)
	var prev []int
	for i, hash := range m.Blocks {
		if err := ctx.Err(); err != nil {
			return m, nil, err
		}
		if int64(i)*api.BlockSize+api.BlockLen(m.Entry.Size, int64(i)) > end {
			break
		}
		prev = append(prev, at[hash])
		at[hash] = i + 1
	}

	var missing api.Manifest
	w := getOffsets{file: f}
	buf := make([]byte, api.BlockSize)
blocks:
	for i, hash := range m.Blocks {
		if err := ctx.Err(); err != nil {
			return m, nil, err
		}
		off := int64(i) * api.BlockSize
		length := api.BlockLen(m.Entry.Size, int64(i))
		b := buf[:length]
		for at[hash] != 0 {
			j := at[hash] - 1
			if api.BlockLen(m.Entry.Size, int64(j)) != length {
				return m, nil, api.Errorf(api.CodeInternal, "The drive listed one block with two different lengths.")
			}
			if _, err := src.ReadAt(b, int64(j)*api.BlockSize); err != nil {
				return m, nil, err
			}
			if api.HashBlock(b) != hash {
				if err := ctx.Err(); err != nil {
					return m, nil, err
				}
				at[hash] = prev[j]
				continue
			}
			if _, err := f.WriteAt(b, off); err != nil {
				return m, nil, err
			}
			continue blocks
		}
		missing.Blocks = append(missing.Blocks, hash)
		missing.Entry.Size += length
		w.offsets = append(w.offsets, off)
	}
	return missing, w, nil
}

// Replace an existing checkpoint atomically so another interruption cannot
// leave us with neither copy. Remove it only after publishing the file.
func (p *getPart) updateOld(tmp string) error {
	now, err := p.root.Lstat(p.name)
	if err != nil {
		return err
	}
	if !os.SameFile(p.old, now) || now.Size() != p.old.Size() || !now.ModTime().Equal(p.old.ModTime()) {
		return errors.New("The partial file changed. It was left alone.")
	}
	if tmp != "" {
		return p.root.Rename(tmp, p.name)
	}
	return p.root.Remove(p.name)
}

// Access refusals and stale revisions must not create or advance a part.
func keepGetProgress(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	switch api.CodeOf(err) {
	case api.CodeUnavailable, api.CodeRateLimited, api.CodeInternal:
		return true
	}
	return false
}

// keep closes the temporary file and saves progress on a controlled stop.
// No side file is needed during an ordinary successful transfer.
func (p *getPart) keep(f *os.File, tmp string, c *fileCall) {
	info, err := f.Stat()
	if err == nil && info.Size() == 0 {
		f.Close()
		return
	}
	if err == nil && p.entry.Exec {
		err = f.Chmod(0o600)
	}
	if err == nil {
		_, err = f.WriteAt([]byte(p.trailer), info.Size())
	}
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err == nil {
		if now, statErr := p.root.Lstat(tmp); statErr != nil || !os.SameFile(info, now) {
			err = errors.New("The temporary file changed during the download.")
		}
	}
	if err == nil {
		if p.old != nil {
			err = p.updateOld(tmp)
		} else {
			err = p.root.Link(tmp, p.name)
		}
	}
	if err != nil {
		fmt.Fprintf(c.env.Stderr, "Could not keep progress at %s. %v\n", oneLine(p.path()), err)
		return
	}
	id := cmp.Or(recoveryArg(p.entry.ID), `"<file ID>"`)
	dest := cmp.Or(recoveryArg(p.dest), `"<local path>"`)
	fmt.Fprintf(c.env.Stderr, "Progress saved in %s. Retry with bonito get --resume --drive %s --file-id %s --rev %d -- %s\n", oneLine(p.path()), p.drive, id, p.entry.Rev, dest)
}
