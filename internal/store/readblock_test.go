package store

import (
	"bytes"
	"io"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestReadBlockInlineBoundary(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer checkClose(t, s)
	for _, size := range []int{api.MaxInline, api.MaxInline + 1} {
		data := noise(size)
		hash := api.HashBlock(data)
		check(t, d.PutBlock(bg, hash, data))
		for _, part := range []struct {
			offset, length int64
			want           []byte
		}{
			{0, -1, data},
			{100, 50, data[100:150]},
			{int64(size) - 1, 2, data[size-1:]},
			{int64(size), -1, nil},
			{0, 0, nil},
		} {
			r, err := d.ReadBlock(bg, hash, part.offset, part.length)
			check(t, err)
			got, err := io.ReadAll(r)
			checkClose(t, r)
			check(t, err)
			if !bytes.Equal(got, part.want) {
				t.Errorf("size %d, range (%d, %d): got %d bytes, want %d", size, part.offset, part.length, len(got), len(part.want))
			}
		}
		for _, offset := range []int64{-1, int64(size) + 1} {
			if _, err := d.ReadBlock(bg, hash, offset, -1); api.CodeOf(err) != api.CodeInvalid {
				t.Errorf("size %d, offset %d: %v", size, offset, err)
			}
		}
	}
}

func TestReadBlockDamagedInline(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer checkClose(t, s)
	data := []byte("small block")
	hash := api.HashBlock(data)
	check(t, d.PutBlock(bg, hash, data))
	// The upload still grants access, even when the block row goes missing.
	for _, step := range []struct {
		change string
		want   api.Code
	}{
		{`UPDATE small SET data = x'00' WHERE block = (SELECT n FROM blocks WHERE hash = ?)`, api.CodeInternal},
		{`DELETE FROM small WHERE block = (SELECT n FROM blocks WHERE hash = ?)`, api.CodeInternal},
		{`DELETE FROM blocks WHERE hash = ?`, api.CodeNotFound},
	} {
		check(t, s.write(bg, func(x *txn) error { return x.exec(step.change, raw(hash)) }))
		if _, err := d.ReadBlock(bg, hash, 0, -1); err == nil || api.CodeOf(err) != step.want {
			t.Fatalf("after %s: got %v, want %s", step.change, err, step.want)
		}
	}
}
