package vfs

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
)

// appendPath takes a drive path. Options name files below the mount root.
func (f *FS) appendPath(path string) bool {
	relative := strings.TrimPrefix(strings.TrimPrefix(path, f.prefix), "/")
	return slices.Contains(f.opt.AppendLogs, relative)
}

// logTarget finds the matching server file under the mount lock. When both
// writers created it, the server's node waits behind the local one until
// bind sees a successful save.
func (f *FS) logTarget(it *item) (string, view, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := it.n
	path := f.path(n)
	if n.ID != it.id || n.Gone || n.Lost || !n.shown() || !f.appendPath(path) {
		return "", view{}, false
	}
	if it.id == "" {
		if path != it.op.Path {
			return "", view{}, false
		}
		parent := f.nodes[n.Parent]
		if parent == nil {
			return "", view{}, false
		}
		for _, other := range f.shadows {
			if other.ID != "" && other.RParent == parent.ID && other.RName == n.Name &&
				!other.Folder && !other.Dirty && !other.Gone && !other.Lost {
				n = other
				break
			}
		}
	} else if !f.placed(n) {
		return "", view{}, false
	} else if it.op.Base == 0 && (n.fused == nil || n.fused.rev != 0 || n.fused.cid != api.ContentID(0, nil)) {
		// Only a prior combined creation proves the empty base. A blind
		// replacement of a file we have never read also has Base zero.
		return "", view{}, false
	}
	return path, view{cid: n.RCID, src: n.ID, rev: n.RRev, size: n.RSize}, n.ID == "" || n.RExec == it.op.Exec
}

// appendLog handles only paths whose writers agreed on independent records.
// NFS gives us offsets, so even for these paths we check the saved bytes.
// A race after this check goes through refused, which catches up and replans.
func (f *FS) appendLog(ctx context.Context, it *item) (bool, error) {
	op := &it.op
	if len(f.opt.AppendLogs) == 0 {
		return false, nil
	}
	path, current, eligible := f.logTarget(it)
	if !eligible {
		return false, nil
	}
	if current.rev == op.Base {
		op.OnConflict = api.Refuse
		return true, nil
	}

	ctx, cancel := f.patience(ctx)
	defer cancel()
	// Two creations share the empty file as their base.
	m := api.Manifest{Entry: api.Entry{Path: path, Exec: op.Exec, CID: api.ContentID(0, nil)}}
	if op.Base != 0 {
		var err error
		m, err = f.drive.Manifest(ctx, op.ID, op.Base)
		if err != nil {
			return false, logReadError(err)
		}
	}
	old := m.Entry
	if old.Path != path || old.Exec != op.Exec || old.Size < 0 || old.Size >= op.Content.Size || old.Size > current.size {
		return false, nil
	}
	// Bound work by the growth on either side, independent of the log's age.
	if max(current.size, op.Content.Size)-old.Size > api.BlockSize ||
		int64(len(m.Blocks)) != api.BlockCount(old.Size) || api.ContentID(old.Size, m.Blocks) != old.CID {
		return false, nil
	}
	blocks, err := f.manifest(ctx, current.cid, current.src, current.rev, current.size)
	if err != nil {
		return false, logReadError(err)
	}
	prefix := m.Blocks[:max(0, len(m.Blocks)-1)]
	now, err := f.logTail(ctx, prefix, api.Content{Size: current.size, Blocks: blocks})
	if err != nil || now == nil {
		return false, logReadError(err)
	}
	own, err := f.logTail(ctx, prefix, *op.Content)
	if err != nil || own == nil {
		return false, logReadError(err)
	}
	// Check the old final block too. Appending a byte changes its hash.
	base := own[:old.Size-int64(len(prefix))*api.BlockSize]
	if len(base) > 0 && api.HashBlock(base) != m.Blocks[len(prefix)] {
		return false, nil
	}
	f.mu.Lock()
	was := it.n.fused
	f.mu.Unlock()
	if was != nil && was.rev == op.Base && (!bytes.HasPrefix(own, was.edit) || !adds(was.edit, now)) {
		// An earlier combined save has since been edited or undone.
		return false, nil
	}
	joined, ok := joinLog(base, now, own)
	if !ok {
		return false, nil
	}
	content := &api.Content{Size: int64(len(prefix))*api.BlockSize + int64(len(joined))}
	if limit := f.maxFile(); limit > 0 && content.Size > limit {
		return false, nil
	}
	if content.Size <= api.MaxInline {
		content.Inline = joined
	} else {
		content.Blocks = slices.Clone(prefix)
		for part := range slices.Chunk(joined, api.BlockSize) {
			hash := api.HashBlock(part)
			if !slices.Contains(blocks[len(prefix):], hash) {
				if err := f.drive.PutBlock(ctx, hash, part); err != nil {
					return false, err
				}
			}
			content.Blocks = append(content.Blocks, hash)
		}
	}
	// Keep the local snapshot separate from what goes to the server. The
	// writer may save again without having seen the combined version.
	it.made, it.own = &fused{rev: op.Base, cid: old.CID}, op.Content.Inline
	op.ID, op.Base, op.Path, op.OnConflict = current.src, current.rev, path, api.Refuse
	op.Content = content
	return true, nil
}

// logTail verifies the unchanged blocks, then reads just the end from the
// cache or the server. The local version has already been uploaded by fill.
func (f *FS) logTail(ctx context.Context, prefix []string, c api.Content) ([]byte, error) {
	if c.Inline != nil {
		if len(prefix) != 0 || int64(len(c.Inline)) != c.Size {
			return nil, nil
		}
		return c.Inline, nil
	}
	if int64(len(c.Blocks)) != api.BlockCount(c.Size) || len(c.Blocks) < len(prefix) || !slices.Equal(c.Blocks[:len(prefix)], prefix) {
		return nil, nil
	}
	tail := make([]byte, c.Size-int64(len(prefix))*api.BlockSize)
	for i, hash := range c.Blocks[len(prefix):] {
		part := tail[i*api.BlockSize : min((i+1)*api.BlockSize, len(tail))]
		if err := f.whole(ctx, hash, int64(len(part)), part, 0); err != nil {
			return nil, err
		}
	}
	return tail, nil
}

// A revision outside the mount's access cannot prove an append. The regular
// save still lets the server decide whether to keep a conflict copy.
func logReadError(err error) error {
	if err == nil || api.CodeOf(err) == api.CodeNotFound || api.CodeOf(err) == api.CodeForbidden {
		return nil
	}
	return err
}

// joinLog keeps the server's order. A program can keep saving an earlier
// snapshot after some of its rows have reached the server. Only an ordered
// prefix of its additions may already be present.
func joinLog(base, now, own []byte) ([]byte, bool) {
	if !bytes.HasPrefix(now, base) || !bytes.HasPrefix(own, base) || len(own) <= len(base) {
		return nil, false
	}
	if len(base) > 0 && (base[len(base)-1] != '\n' || bytes.IndexByte(base, 0) >= 0) {
		return nil, false
	}
	for _, b := range [][]byte{now[len(base):], own[len(base):]} {
		if len(b) > 0 && (b[len(b)-1] != '\n' || !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0) {
			return nil, false
		}
	}
	positions := make(map[string]int)
	pos := 0
	for line := range bytes.Lines(now[len(base):]) {
		pos++
		if positions[string(line)] != 0 {
			return nil, false
		}
		positions[string(line)] = pos
	}
	start, last := len(base), 0
	fresh := false
	for line := range bytes.Lines(own[len(base):]) {
		index, seen := positions[string(line)]
		switch {
		case !seen:
			fresh = true
			positions[string(line)] = 0
		case fresh || index <= last:
			return nil, false
		default:
			start += len(line)
			last = index
		}
	}
	return append(now, own[start:]...), true
}
