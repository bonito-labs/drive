package store

import (
	"context"
	"iter"
	"math"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
	"github.com/bonito-labs/drive/internal/search"
)

func (d *Drive) Grep(ctx context.Context, opt api.GrepOptions) (api.GrepPage, error) {
	d.s.touch()
	return d.s.index.Grep(ctx, source{d}, opt)
}

func (d *Drive) Search(ctx context.Context, opt api.SearchOptions) (api.SearchPage, error) {
	d.s.touch()
	return d.s.index.Search(ctx, source{d}, opt)
}

// source is a drive as a search reads it.
type source struct{ d *Drive }

func (s source) listingKey() string { return s.d.s.epoch + "/" + s.d.id }

func (s source) Files(ctx context.Context, folder, from string) iter.Seq2[search.File, error] {
	return func(yield func(search.File, error) bool) {
		if files, ok, err := s.smallFolder(ctx, folder); err != nil {
			yield(search.File{}, err)
			return
		} else if ok {
			for _, f := range files {
				if f.Path >= from && !yield(f, nil) {
					break
				}
			}
			return
		}
		l, within, err := s.listing(ctx, folder)
		if err != nil {
			yield(search.File{}, err)
			return
		}
		l.In(within, from)(yield)
	}
}

// listing returns the files of the drive and the folder of them that the caller
// asked for and may see.
func (s source) listing(ctx context.Context, folder string) (l search.Listing, within string, err error) {
	whole := searchDrive{&Drive{s: s.d.s, n: s.d.n, id: s.d.id}}
	for range 100 {
		if l, err = s.d.s.index.Listing(ctx, s.listingKey(), whole); err != nil {
			return l, "", err
		}
		same := false
		err = s.d.view(ctx, func(a access) error {
			// A path names the same folder in both only if they are of one moment.
			same = a.seq == l.Seq || a.path == "" && folder == ""
			var err error
			_, within, err = a.searchFolder(folder)
			return err
		})
		if err != nil || same {
			return l, within, err
		}
	}
	return l, "", api.Errorf(api.CodeUnavailable, "The drive is changing too fast to search one folder. Try again.")
}

// searchFolder resolves a request to the folder it covers inside this grant.
func (a access) searchFolder(folder string) (string, string, error) {
	var id string
	if folder != "" {
		n, ok, err := a.tree.find(folder)
		if err != nil {
			return "", "", err
		}
		if !ok || n.Kind != api.Folder || !a.sees(folder) && !names.Within(a.path, folder) {
			return "", "", notFound()
		}
		id = n.ID
	}
	if names.Within(a.path, folder) {
		return a.folder, a.path, nil
	}
	return id, folder, nil
}

// ReadsAhead is 0 where blocks are on this computer. Blocks of shared data know
// how to give way to others, so several files can be read at once there.
func (s source) ReadsAhead() int {
	if s.d.s.shared() != nil {
		return 8
	} else if _, ok := s.d.s.blobs.(*Disk); ok {
		return 0
	}
	return 1
}

func (s source) Read(ctx context.Context, f search.File, buf []byte) ([]byte, error) {
	return s.ReadBlocks(ctx, f, 0, math.MaxInt64, buf[:0])
}

// ReadLater is Read for the index, whose downloads give way to all others.
func (s source) ReadLater(ctx context.Context, f search.File, buf []byte) ([]byte, error) {
	return s.Read(context.WithValue(ctx, givesWay{}, true), f, buf)
}

// ReadBlocks appends the blocks of the file from first up to last to buf. It
// asks for large ones only after it let go of the reader of the store, which
// others would wait for as long as a download takes.
func (s source) ReadBlocks(ctx context.Context, f search.File, first, last int64, buf []byte) ([]byte, error) {
	var blocks []string
	var small [][]byte // by block; nil for a large one
	if err := s.d.s.read(ctx, func(q *conn) error {
		var err error
		if blocks, err = q.fileBlocks(f.CID, f.Size); err != nil {
			return err
		}
		n := int64(len(blocks))
		blocks = blocks[min(first, n):min(last, n)]
		small = make([][]byte, len(blocks))
		for i, hash := range blocks {
			if _, err := q.get(smallBlock, []any{raw(hash)}, &small[i]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return buf, err
	}
	for i, hash := range blocks {
		data := small[i]
		if data == nil {
			var err error
			if data, err = s.d.s.large(ctx, hash); err != nil {
				return buf, s.d.s.fault(err)
			}
		}
		buf = append(buf, data...)
	}
	return buf, nil
}
