package client

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type downloadSource struct {
	api.Drive
	blocks map[string][]byte
	reads  atomic.Int32
}

func (d *downloadSource) ReadBlock(_ context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	d.reads.Add(1)
	data, ok := d.blocks[hash]
	if !ok || offset != 0 || length < 0 {
		return nil, errors.New("unexpected block request")
	}
	return io.NopCloser(bytes.NewReader(data[:min(length, int64(len(data)))])), nil
}

type downloadWriter func([]byte, int64) (int, error)

func (w downloadWriter) WriteAt(p []byte, off int64) (int, error) { return w(p, off) }

func TestDownloadReadsEachBlockOnce(t *testing.T) {
	zero := make([]byte, api.BlockSize)
	data := bytes.Repeat([]byte{1}, api.BlockSize)
	tail := []byte("end")
	for _, tc := range []struct {
		name  string
		parts [][]byte
	}{
		{"empty", nil},
		{"repeated", [][]byte{zero, zero, zero}},
		{"mixed", [][]byte{zero, data, zero, data, zero, zero, data, tail}},
		{"unique", [][]byte{data, zero, tail}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &downloadSource{blocks: map[string][]byte{}}
			var m api.Manifest
			for _, p := range tc.parts {
				h := api.HashBlock(p)
				d.blocks[h] = p
				m.Blocks = append(m.Blocks, h)
				m.Entry.Size += int64(len(p))
			}
			writes := make([]atomic.Int32, len(tc.parts))
			w := downloadWriter(func(p []byte, off int64) (int, error) {
				i := off / api.BlockSize
				if off < 0 || off%api.BlockSize != 0 || i >= int64(len(tc.parts)) || !bytes.Equal(p, tc.parts[i]) {
					t.Errorf("wrong data at offset %d (%d bytes)", off, len(p))
				} else {
					writes[i].Add(1)
				}
				return len(p), nil
			})
			if err := Download(t.Context(), d, m, w); err != nil {
				t.Fatal(err)
			}
			if got := int(d.reads.Load()); got != len(d.blocks) {
				t.Errorf("read %d blocks, want %d", got, len(d.blocks))
			}
			for i := range writes {
				if got := writes[i].Load(); got != 1 {
					t.Errorf("block %d written %d times", i, got)
				}
			}
		})
	}
}

func TestDownloadRepeatedBlockFailures(t *testing.T) {
	data := make([]byte, api.BlockSize)
	h := api.HashBlock(data)
	d := &downloadSource{blocks: map[string][]byte{h: data}}
	m := api.Manifest{Entry: api.Entry{Size: 3 * api.BlockSize}, Blocks: []string{h, h, h}}
	var writes atomic.Int32
	w := downloadWriter(func(p []byte, _ int64) (int, error) { writes.Add(1); return len(p), nil })
	if err := Download(t.Context(), d, m, w); err != nil {
		t.Fatal(err)
	}
	// A later get must read and verify the block again.
	corrupt := bytes.Clone(data)
	corrupt[0]++
	for _, bad := range [][]byte{corrupt, data[:len(data)-1]} {
		d.blocks[h] = bad
		writes.Store(0)
		if err := Download(t.Context(), d, m, w); err == nil || writes.Load() != 0 {
			t.Errorf("damaged block of %d bytes: %v, %d writes", len(bad), err, writes.Load())
		}
	}
	d.blocks[h] = data
	// The same hash cannot describe both a full block and a short final one.
	for _, size := range []int64{-1, 2 * api.BlockSize, 3*api.BlockSize - 1} {
		bad := m
		bad.Entry.Size = size
		writes.Store(0)
		if err := Download(t.Context(), d, bad, w); err == nil || writes.Load() != 0 {
			t.Errorf("invalid size %d: %v, %d writes", size, err, writes.Load())
		}
	}

	for _, tc := range []struct {
		name string
		want error
	}{
		{"short", io.ErrShortWrite},
		{"error", io.ErrClosedPipe},
		{"cancel", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			writes.Store(0)
			err := Download(ctx, d, m, downloadWriter(func(p []byte, _ int64) (int, error) {
				if writes.Add(1) == 2 {
					switch tc.want {
					case io.ErrShortWrite:
						return len(p) - 1, nil
					case io.ErrClosedPipe:
						return 0, tc.want
					case context.Canceled:
						cancel()
					}
				}
				return len(p), nil
			}))
			if !errors.Is(err, tc.want) || writes.Load() != 2 {
				t.Fatalf("got %v after %d writes, want %v after 2", err, writes.Load(), tc.want)
			}
		})
	}
}
