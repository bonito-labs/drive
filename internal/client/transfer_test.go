package client

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type uploadSource func([]byte, int64)

func (read uploadSource) ReadAt(p []byte, off int64) (int, error) {
	for i := range p {
		p[i] = 0
	}
	read(p, off)
	return len(p), nil
}

type uploadTarget struct {
	api.Drive
	cached bool
	puts   atomic.Int32
}

func (d *uploadTarget) MissingBlocks(_ context.Context, hashes []string) ([]string, error) {
	if d.cached {
		return nil, nil
	}
	return hashes, nil
}

func (d *uploadTarget) PutBlock(_ context.Context, _ string, _ []byte) error {
	d.puts.Add(1)
	return nil
}

// The first pass finds identical blocks. Each occurrence can change independently,
// even when the server already has those bytes.
func TestUploadChecksEveryRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		size   int64
		at     int64
		cached bool
	}{
		{"inline", api.MaxInline, 0, false},
		{"on the drive", api.MaxInline + 1, 0, true},
		{"second occurrence", 2 * api.BlockSize, api.BlockSize, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &uploadTarget{cached: tc.cached}
			var seen atomic.Bool
			source := uploadSource(func(p []byte, off int64) {
				if off == tc.at && seen.Swap(true) {
					p[0]++
				}
			})
			if content, err := Upload(t.Context(), d, source, tc.size); content != nil || api.CodeOf(err) != api.CodeInvalid {
				t.Fatalf("accepted changing content: %v", err)
			}
		})
	}
}

func TestUploadChecksEarlierBlocksAfterReadingTheLast(t *testing.T) {
	const last = window * api.BlockSize
	d := &uploadTarget{}
	var changed atomic.Bool
	source := uploadSource(func(p []byte, off int64) {
		if off == last {
			changed.Store(true)
		}
		if changed.Load() {
			p[0]++
		}
	})
	if content, err := Upload(t.Context(), d, source, last+1); content != nil || api.CodeOf(err) != api.CodeInvalid {
		t.Fatalf("accepted the old beginning and the new end: %v", err)
	}
}

func TestUploadSendsARepeatedBlockOnce(t *testing.T) {
	d := &uploadTarget{}
	source := uploadSource(func([]byte, int64) {})
	content, err := Upload(t.Context(), d, source, 2*api.BlockSize)
	if err != nil || len(content.Blocks) != 2 || content.Blocks[0] != content.Blocks[1] || d.puts.Load() != 1 {
		t.Fatalf("content %v, puts %d, error %v", content, d.puts.Load(), err)
	}
}

type uploadRead func([]byte) (int, error)

func (read uploadRead) ReadAt(p []byte, _ int64) (int, error) {
	return read(p)
}

// A ReaderAt may return EOF along with the last byte. A short read on
// the second pass must still fail, even if the server has the block.
func TestUploadFinalRead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		size   int64
		cached bool
	}{
		{"inline", api.MaxInline, false},
		{"missing", api.MaxInline + 1, false},
		{"cached", api.MaxInline + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := make([]byte, tc.size)
			for _, fault := range []error{nil, io.EOF, io.ErrUnexpectedEOF} {
				d := &uploadTarget{cached: tc.cached}
				reads := 0
				source := uploadRead(func(p []byte) (int, error) {
					reads++
					if fault != nil && reads == 2 {
						return copy(p, data[:len(data)-1]), fault
					}
					return copy(p, data), io.EOF
				})
				content, err := Upload(t.Context(), d, source, tc.size)
				if fault == nil {
					if err != nil || content == nil || content.Size != tc.size {
						t.Fatalf("full read with EOF: %v", err)
					}
					continue
				}
				if content != nil || d.puts.Load() != 0 {
					t.Fatalf("accepted short read with %v", fault)
				}
				if fault == io.EOF {
					if api.CodeOf(err) != api.CodeInvalid {
						t.Fatalf("truncated file: got %v", err)
					}
				} else if !errors.Is(err, fault) {
					t.Fatalf("interrupted read: got %v, want %v", err, fault)
				}
			}
		})
	}
}
