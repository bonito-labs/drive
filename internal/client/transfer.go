package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"sync"

	"github.com/bonito-labs/drive/internal/api"
)

// parallel is how many blocks move at once, and so how many are in memory.
const parallel = 6

// window is how many blocks Upload checks with the server at a time.
const window = 32

var buffers = sync.Pool{New: func() any { return new([api.BlockSize]byte) }}

// each runs do for every index below n, a few at a time, with a block buffer of
// its own. The first error stops the rest.
func each(ctx context.Context, n int, do func(ctx context.Context, i int, buf []byte) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(n, parallel) {
		wg.Go(func() {
			buf := buffers.Get().(*[api.BlockSize]byte)
			defer buffers.Put(buf)
			for i := range next {
				if ctx.Err() != nil {
					continue
				}
				if err := do(ctx, i, buf[:]); err != nil {
					cancel(err)
				}
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
	return context.Cause(ctx)
}

func changed() error {
	return api.Errorf(api.CodeInvalid, "The file changed while it was being read. Try again.")
}

// readBlock reads one block of a local file, which must still be that long.
func readBlock(r io.ReaderAt, buf []byte, size int64, i int) ([]byte, error) {
	data := buf[:api.BlockLen(size, int64(i))]
	n, err := r.ReadAt(data, int64(i)*api.BlockSize)
	switch {
	case n == len(data):
		return data, nil
	case errors.Is(err, io.EOF):
		return nil, changed()
	case err == nil:
		err = io.ErrNoProgress
	}
	return nil, err
}

// Upload sends the blocks the server lacks, a few at a time, and returns content
// for a put. Small content comes back inline. Calling it again after a failure
// resends only what is missing.
func Upload(ctx context.Context, d api.Drive, r io.ReaderAt, size int64) (*api.Content, error) {
	if size < 0 {
		return nil, api.Errorf(api.CodeInvalid, "A file cannot have a negative size.")
	}
	if size <= api.MaxInline {
		data := make([]byte, size)
		if size > 0 {
			if _, err := readBlock(r, data, size, 0); err != nil {
				return nil, err
			}
			again, err := readBlock(r, make([]byte, size), size, 0)
			if err != nil {
				return nil, err
			}
			if !bytes.Equal(data, again) {
				return nil, changed()
			}
		}
		return &api.Content{Size: size, Inline: data}, nil
	}
	content := &api.Content{Size: size, Blocks: make([]string, api.BlockCount(size))}
	send := make([]bool, len(content.Blocks))
	first := map[string]int{}
	for start := 0; start < len(content.Blocks); start += window {
		part := content.Blocks[start:min(start+window, len(content.Blocks))]
		if err := each(ctx, len(part), func(_ context.Context, i int, buf []byte) error {
			data, err := readBlock(r, buf, size, start+i)
			if err == nil {
				part[i] = api.HashBlock(data)
			}
			return err
		}); err != nil {
			return nil, err
		}
		var fresh []string
		for i, hash := range part {
			if _, seen := first[hash]; !seen {
				first[hash] = start + i
				fresh = append(fresh, hash)
			}
		}
		if len(fresh) == 0 {
			continue
		}
		missing, err := d.MissingBlocks(ctx, fresh)
		if err != nil {
			return nil, err
		}
		for _, hash := range missing {
			i, ok := first[hash]
			if !ok || i < start {
				return nil, api.Errorf(api.CodeInternal, "The server asked for a block that was not offered.")
			}
			send[i] = true
		}
	}
	// A save can change an earlier block while we read the last one.
	// Check every offset again, including repeated blocks and ones the
	// server already has. Only the first copy of a missing block goes out.
	if err := each(ctx, len(content.Blocks), func(ctx context.Context, i int, buf []byte) error {
		data, err := readBlock(r, buf, size, i)
		if err != nil {
			return err
		}
		if api.HashBlock(data) != content.Blocks[i] {
			return changed()
		}
		if send[i] {
			return d.PutBlock(ctx, content.Blocks[i], data)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return content, nil
}

func checkManifest(m api.Manifest) error {
	if m.Entry.Size < 0 || int64(len(m.Blocks)) != api.BlockCount(m.Entry.Size) {
		return api.Errorf(api.CodeInternal, "The server listed the wrong number of blocks for %s.", m.Entry.Path)
	}
	return nil
}

// fetchRange fills p from one block, checking it when p is all of it.
func fetchRange(ctx context.Context, d api.Drive, hash string, p []byte, start int64, whole bool) error {
	body, err := d.ReadBlock(ctx, hash, start, int64(len(p)))
	if err != nil {
		return err
	}
	defer body.Close()
	if _, err := io.ReadFull(body, p); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return damaged()
		}
		return err
	}
	if whole && api.HashBlock(p) != hash {
		return damaged()
	}
	return nil
}

// Download writes a file revision to w, fetching and verifying each distinct
// block once. Several blocks can be in flight at a time.
func Download(ctx context.Context, d api.Drive, m api.Manifest, w io.WriterAt) error {
	if err := checkManifest(m); err != nil {
		return err
	}
	// Link repeated positions so the worker can write them all before giving
	// back its buffer. Zero ends a chain since it can never be a later index.
	first := make([]int, 0, len(m.Blocks))
	next := make([]int, len(m.Blocks))
	last := map[string]int{}
	for i, hash := range m.Blocks {
		if err := context.Cause(ctx); err != nil {
			return err
		}
		if prev, ok := last[hash]; ok {
			if api.BlockLen(m.Entry.Size, int64(i)) != api.BlockSize {
				return damaged() // A short final block cannot repeat a full one.
			}
			next[prev] = i
		} else {
			first = append(first, i)
		}
		last[hash] = i
	}
	return each(ctx, len(first), func(ctx context.Context, j int, buf []byte) error {
		i := first[j]
		data := buf[:api.BlockLen(m.Entry.Size, int64(i))]
		if err := fetchRange(ctx, d, m.Blocks[i], data, 0, true); err != nil {
			return err
		}
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			n, err := w.WriteAt(data, int64(i)*api.BlockSize)
			if err != nil {
				return err
			}
			if n != len(data) {
				return io.ErrShortWrite
			}
			i = next[i]
			if i == 0 {
				return nil
			}
		}
	})
}

// Stream writes length bytes of a file revision from start on to w, in order.
// Several blocks can be in flight at a time, and each one is checked before it is
// written if all of it was asked for.
func Stream(ctx context.Context, r *api.Reader, start, length int64, w io.Writer) error {
	if length <= 0 {
		return nil
	}
	first, end := start/api.BlockSize, start+length
	n := int((end-1)/api.BlockSize - first + 1)
	// No two of the blocks in flight share a turn, since each waits for the one before it.
	var turns [parallel]chan struct{}
	for i := range turns {
		turns[i] = make(chan struct{}, 1)
	}
	turns[0] <- struct{}{}
	written := 0
	err := each(ctx, n, func(ctx context.Context, i int, buf []byte) error {
		block := (first + int64(i)) * api.BlockSize
		from := max(start, block)
		data := buf[:min(end, block+api.BlockSize)-from]
		got, failed := r.WithContext(ctx).ReadAt(data, from)
		select {
		case <-turns[i%parallel]:
		case <-ctx.Done():
			return ctx.Err()
		}
		if got > 0 {
			if n, err := w.Write(data[:got]); err != nil {
				return err
			} else if n != got {
				return io.ErrShortWrite
			}
		}
		if failed != nil {
			return failed
		}
		written++
		turns[(i+1)%parallel] <- struct{}{}
		return nil
	})
	switch {
	case written == n:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	}
	return err
}

// Reader reads one file revision at any offset, fetching only the parts asked
// for. ReadAt asks for exactly its range. Read keeps one request open to the end
// of the block, so reading on costs no more requests.
type Reader struct {
	ctx context.Context
	d   api.Drive
	m   api.Manifest
	bad error

	mu     sync.Mutex
	at     int64 // where Read is
	limit  int64 // where Read stops asking, if past at
	body   io.ReadCloser
	bodyAt int64
	end    int64     // where body ends
	sum    hash.Hash // nil unless body is a whole block
	want   string
}

// NewReader reads the revision m lists.
func NewReader(ctx context.Context, d api.Drive, m api.Manifest) *Reader {
	return &Reader{ctx: ctx, d: d, m: m, bad: checkManifest(m)}
}

// Limit says Read will not be asked for anything from end on.
func (r *Reader) Limit(end int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.limit = end
}

// ReadAt implements io.ReaderAt.
func (r *Reader) ReadAt(p []byte, off int64) (int, error) {
	if r.bad != nil {
		return 0, r.bad
	}
	if off < 0 {
		return 0, api.Errorf(api.CodeInvalid, "An offset cannot be negative.")
	}
	done := 0
	for done < len(p) {
		at := off + int64(done)
		if at >= r.m.Entry.Size {
			return done, io.EOF
		}
		i := at / api.BlockSize
		length, start := api.BlockLen(r.m.Entry.Size, i), at%api.BlockSize
		want := min(length-start, int64(len(p)-done))
		if err := fetchRange(r.ctx, r.d, r.m.Blocks[i], p[done:done+int(want)], start, want == length); err != nil {
			return done, err
		}
		done += int(want)
	}
	return done, nil
}

// Read implements io.Reader.
func (r *Reader) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.bad != nil {
		return 0, r.bad
	}
	if r.at >= r.m.Entry.Size {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	if r.body == nil || r.bodyAt != r.at || r.at >= r.end {
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	n, err := r.body.Read(p[:min(int64(len(p)), r.end-r.at)])
	if r.sum != nil {
		r.sum.Write(p[:n])
	}
	r.at += int64(n)
	r.bodyAt = r.at
	switch {
	case r.at >= r.end:
		sum := r.sum
		r.drop()
		// The last bytes are withheld, so that damaged data never looks complete.
		if sum != nil && hex.EncodeToString(sum.Sum(nil)) != r.want {
			r.at -= int64(n)
			return 0, damaged()
		}
		return n, nil
	case errors.Is(err, io.EOF):
		r.drop()
		return n, damaged()
	case err != nil:
		r.drop()
	}
	return n, err
}

func (r *Reader) open() error {
	r.drop()
	i := r.at / api.BlockSize
	start, length := r.at%api.BlockSize, api.BlockLen(r.m.Entry.Size, i)
	blockEnd := i*api.BlockSize + length
	end := blockEnd
	if r.limit > r.at {
		end = min(end, r.limit)
	}
	body, err := r.d.ReadBlock(r.ctx, r.m.Blocks[i], start, end-r.at)
	if err != nil {
		return err
	}
	r.body, r.bodyAt, r.end = body, r.at, end
	if start == 0 && end == blockEnd {
		r.sum, r.want = sha256.New(), r.m.Blocks[i]
	}
	return nil
}

func (r *Reader) drop() {
	if r.body != nil {
		r.body.Close()
	}
	r.body, r.sum = nil, nil
}

// Seek implements io.Seeker.
func (r *Reader) Seek(offset int64, whence int) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch whence {
	case io.SeekCurrent:
		offset += r.at
	case io.SeekEnd:
		offset += r.m.Entry.Size
	}
	if offset < 0 {
		return 0, api.Errorf(api.CodeInvalid, "An offset cannot be negative.")
	}
	r.at = offset
	return offset, nil
}

// Close implements io.Closer.
func (r *Reader) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drop()
	return nil
}
