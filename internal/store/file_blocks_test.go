package store

import (
	"bytes"
	"slices"
	"strconv"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestFileBlocks(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	ctx := t.Context()
	src := source{d.(*Drive)}
	data := bytes.Repeat([]byte("a"), api.BlockSize+1)
	data[api.BlockSize] = 'b'
	for _, size := range []int{0, 1, api.BlockSize, api.BlockSize + 1} {
		name := strconv.Itoa(size)
		want := data[:size]
		e := save(t, d, name, 0, send(t, d, want))
		var hashes []string
		for block := range slices.Chunk(want, api.BlockSize) {
			hashes = append(hashes, api.HashBlock(block))
		}
		m, err := d.Manifest(ctx, e.ID, e.Rev)
		if err != nil || m.Blocks == nil || !slices.Equal(m.Blocks, hashes) {
			t.Fatalf("manifest for %d bytes: got %v, %v, want %v", size, m.Blocks, err, hashes)
		}
		files := listingFiles(t, src.Files(ctx, "", name))
		if len(files) == 0 || files[0].ID != e.ID {
			t.Fatalf("missing file %s", name)
		}
		got, err := src.Read(ctx, files[0], nil)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("search read for %d bytes: got %d bytes, %v", size, len(got), err)
		}
	}
}
