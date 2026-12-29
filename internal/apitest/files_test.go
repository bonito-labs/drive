package apitest

import (
	"bytes"
	"io"
	"math/rand/v2"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestFiles(t *testing.T) {
	d := NewMem("test").Open(Grant{Actor: api.Actor{User: "u", Name: "Ada"}})
	random := rand.New(rand.NewPCG(1, 2))
	for _, size := range []int{0, 1, api.MaxInline, api.MaxInline + 1, api.BlockSize - 1, api.BlockSize, api.BlockSize + 1, 2*api.BlockSize + 7} {
		want := make([]byte, size)
		for i := range want {
			want[i] = byte(random.Uint32())
		}
		content, err := api.Upload(t.Context(), d, io.MultiReader(bytes.NewReader(want[:size/3]), bytes.NewReader(want[size/3:])))
		if err != nil || content.Size != int64(size) || (content.Blocks == nil) != (size <= api.MaxInline) {
			t.Fatalf("size %d: %v, %d bytes in %d blocks", size, err, content.Size, len(content.Blocks))
		}
		done, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "f" + api.NewKey(), Content: content}}})
		if err != nil {
			t.Fatal(err)
		}
		e, got, err := api.ReadFile(t.Context(), d, done.Results[0].Entry.ID, 0, int64(size))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("size %d came back as %d bytes: %v", size, len(got), err)
		}
		if size == 0 {
			continue
		}
		if _, _, err := api.ReadFile(t.Context(), d, e.ID, 0, int64(size)-1); api.CodeOf(err) != api.CodeTooLarge {
			t.Fatalf("limit was not kept: %v", err)
		}
		r, err := api.OpenFile(t.Context(), d, e.ID, e.Rev)
		if err != nil {
			t.Fatal(err)
		}
		for range 20 {
			from := random.IntN(size)
			to := from + random.IntN(size-from+1)
			if _, err := r.Seek(int64(from), io.SeekStart); err != nil {
				t.Fatal(err)
			}
			part, err := io.ReadAll(io.LimitReader(r, int64(to-from)))
			if err != nil || !bytes.Equal(part, want[from:to]) {
				t.Fatalf("size %d, range %d-%d: %v", size, from, to, err)
			}
		}
	}
}
