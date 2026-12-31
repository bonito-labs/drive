package store

import (
	"context"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type countedBlobs struct {
	Blobs
	reads atomic.Int64
}

func (c *countedBlobs) Get(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	c.reads.Add(1)
	return c.Blobs.Get(ctx, hash, offset, length)
}

func TestGrepPagesOfABigFile(t *testing.T) {
	s, owner, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	line := "an ERROR on every line of a long log " + strings.Repeat("and more ", 30) + "\n"
	text := []byte(strings.Repeat(line, 3*api.BlockSize/len(line)))
	big := mustPut(t, d, "team/big.log", 0, text)
	id := d.(*Drive).id
	scoped, err := narrowed(t, s, owner, id, "team", api.AgentToken).Open(t.Context(), id)
	must(t, err)

	blobs := &countedBlobs{Blobs: s.blobs}
	s.blobs = blobs
	pages, found, middle := int64(0), 0, ""
	for opt := (api.GrepOptions{Pattern: "ERROR", Limit: api.MaxPage}); pages == 0 || opt.Cursor != ""; pages++ {
		page, err := scoped.Grep(t.Context(), opt)
		must(t, err)
		if len(page.Matches) > 0 && page.Matches[0].Line != found+1 {
			t.Fatalf("page %d starts at line %d, want %d", pages, page.Matches[0].Line, found+1)
		}
		found += len(page.Matches)
		if opt.Cursor = page.Cursor; pages == 20 {
			middle = page.Cursor
		}
	}
	if want := len(text) / len(line); found != want {
		t.Fatalf("%d lines, want %d", found, want)
	}
	// All of it for the first page and again for the index, then little more
	// than a block for each page.
	if got, most := blobs.reads.Load(), pages+10; got > most {
		t.Errorf("%d pages read %d blocks, want at most %d", pages, got, most)
	}

	// A cursor gives no way back to a file that has left the folder.
	apply(t, d, api.Op{Kind: api.OpMkdir, Path: "private"})
	apply(t, d, api.Op{Kind: api.OpMove, ID: big.ID, Base: big.Rev, To: "private/big.log"})
	page, err := scoped.Grep(t.Context(), api.GrepOptions{Pattern: "ERROR", Cursor: middle})
	if err != nil || len(page.Matches) != 0 || !page.Complete {
		t.Errorf("after the move: %d lines, %v", len(page.Matches), err)
	}
}
