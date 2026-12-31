package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
)

// Reader reads one revision of a file and fetches only the ranges it is asked for.
type Reader struct {
	Manifest
	ctx   context.Context
	drive Drive
	next  int64
}

// OpenFile opens a file revision. Rev 0 is the current one.
func OpenFile(ctx context.Context, d Drive, id string, rev int64) (*Reader, error) {
	m, err := d.Manifest(ctx, id, rev)
	if err != nil {
		return nil, err
	}
	if int64(len(m.Blocks)) != BlockCount(m.Entry.Size) {
		return nil, Errorf(CodeInternal, "The server listed the wrong number of blocks for %s.", m.Entry.Path)
	}
	return &Reader{Manifest: m, ctx: ctx, drive: d}, nil
}

// WithContext returns a reader of the same revision that asks under ctx.
func (r *Reader) WithContext(ctx context.Context) *Reader {
	return &Reader{Manifest: r.Manifest, ctx: ctx, drive: r.drive}
}

// ReadAt implements io.ReaderAt. Whole blocks are checked against their hash.
func (r *Reader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, Errorf(CodeInvalid, "An offset cannot be negative.")
	}
	done := 0
	for done < len(p) {
		at := off + int64(done)
		if at >= r.Entry.Size {
			return done, io.EOF
		}
		i := at / BlockSize
		length := BlockLen(r.Entry.Size, i)
		start := at - i*BlockSize
		want := min(length-start, int64(len(p)-done))
		n, err := r.readBlock(p[done:done+int(want)], r.Blocks[i], start, want == length)
		done += n
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

func (r *Reader) readBlock(p []byte, hash string, start int64, whole bool) (int, error) {
	body, err := r.drive.ReadBlock(r.ctx, hash, start, int64(len(p)))
	if err != nil {
		return 0, err
	}
	defer body.Close()
	n, err := io.ReadFull(body, p)
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	if err == nil && whole && HashBlock(p) != hash {
		return 0, Errorf(CodeInternal, "Part of %s came back damaged. Try again.", r.Entry.Path)
	}
	return n, err
}

// Read implements io.Reader.
func (r *Reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, err := r.ReadAt(p, r.next)
	r.next += int64(n)
	if n > 0 && errors.Is(err, io.EOF) {
		err = nil
	}
	return n, err
}

// Seek implements io.Seeker.
func (r *Reader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += r.next
	case io.SeekEnd:
		offset += r.Entry.Size
	}
	if offset < 0 {
		return 0, Errorf(CodeInvalid, "An offset cannot be negative.")
	}
	r.next = offset
	return offset, nil
}

// ReadFile returns a whole file revision, or CodeTooLarge if it is longer than limit.
func ReadFile(ctx context.Context, d Drive, id string, rev, limit int64) (Entry, []byte, error) {
	r, err := OpenFile(ctx, d, id, rev)
	if err != nil {
		return Entry{}, nil, err
	}
	if r.Entry.Size > limit {
		return r.Entry, nil, Errorf(CodeTooLarge, "%s has %d bytes. The limit here is %d.", r.Entry.Path, r.Entry.Size, limit)
	}
	data := make([]byte, r.Entry.Size)
	if _, err := r.ReadAt(data, 0); err != nil {
		return r.Entry, nil, err
	}
	return r.Entry, data, nil
}

// Upload reads content to its end and returns what a put needs. Small content
// stays inline; the rest is sent in blocks, leaving out those the server holds.
func Upload(ctx context.Context, d Drive, from io.Reader) (*Content, error) {
	buf := make([]byte, MaxInline+1, BlockSize)
	n, end, err := fill(from, buf)
	if err != nil {
		return nil, err
	}
	// The read that fills the probe can return its last byte and EOF together.
	if end && n <= MaxInline {
		return &Content{Size: int64(n), Inline: bytes.Clone(buf[:n])}, nil
	}
	content := &Content{}
	buf = buf[:BlockSize]
	for n > 0 || !end {
		if !end {
			var more int
			if more, end, err = fill(from, buf[n:]); err != nil {
				return nil, err
			}
			n += more
		}
		if n == 0 {
			break
		}
		hash := HashBlock(buf[:n])
		missing, err := d.MissingBlocks(ctx, []string{hash})
		if err == nil && len(missing) > 0 {
			err = d.PutBlock(ctx, hash, buf[:n])
		}
		if err != nil {
			return nil, err
		}
		content.Size += int64(n)
		content.Blocks = append(content.Blocks, hash)
		n = 0
	}
	return content, nil
}

// fill reads until buf is full or the content ends. Unlike io.ReadFull it tells
// the end from a reader that was cut off, which also says io.ErrUnexpectedEOF.
func fill(from io.Reader, buf []byte) (n int, end bool, err error) {
	for n < len(buf) {
		m, err := from.Read(buf[n:])
		n += m
		if err == io.EOF {
			return n, true, nil
		} else if err != nil {
			return n, false, err
		}
	}
	return n, false, nil
}

// NewKey returns a commit key nobody has used.
func NewKey() string { return rand.Text() }
