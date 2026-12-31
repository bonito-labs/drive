package cli

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"

	"golang.org/x/sync/errgroup"

	"github.com/bonito-labs/drive/internal/api"
)

const (
	exportRequests = 8
	// The client gives up on an answer that does not begin within a minute, and on a
	// slow line each one waits for the others. These take 17 seconds at 1 Mbps.
	exportBatch = 256 << 10
)

type exportWork struct {
	item exportItem
	data []byte // nil if the file has to be asked for by itself
}

// sendExport hands every file to the writers, small ones with their content.
func sendExport(ctx context.Context, d api.Drive, root *os.Root, known map[string][]string, items []exportItem, work chan<- exportWork) {
	var requests errgroup.Group
	requests.SetLimit(exportRequests)
	var batch []exportItem
	var size int64
	flush := func() {
		if len(batch) == 0 {
			return
		}
		ask := batch
		batch, size = nil, 0
		requests.Go(func() error {
			gatherExport(ctx, d, ask, work)
			return nil
		})
	}
	for _, it := range items {
		if ctx.Err() != nil {
			break
		}
		e := it.entry
		switch {
		case e.Size == 0 && e.CID == api.ContentID(0, nil):
			work <- exportWork{it, []byte{}}
		case e.Size > 0 && e.Size <= api.MaxInline && api.ValidHash(e.CID) && exportLacks(root, it, known[it.local]):
			if len(batch) == api.MaxReadBlocks || size+e.Size > exportBatch {
				flush()
			}
			batch, size = append(batch, it), size+e.Size
		default:
			work <- exportWork{it, nil}
		}
	}
	flush()
	_ = requests.Wait()
}

// exportLacks guesses whether writeFile will need the content, without reading
// the file that is there.
func exportLacks(root *os.Root, it exportItem, ours []string) bool {
	info, err := root.Lstat(it.local)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	return len(ours) > 0 && !slices.Contains(ours, it.entry.CID) &&
		(info.Size() != it.entry.Size || !info.ModTime().Equal(it.entry.ModTime))
}

// gatherExport gets the content of small files together. A file of one block has
// the name of that block as its content id. What does not come is left to
// writeFile, which also finds out why.
func gatherExport(ctx context.Context, d api.Drive, batch []exportItem, work chan<- exportWork) {
	hashes := make([]string, len(batch))
	for i, it := range batch {
		hashes[i] = it.entry.CID
	}
	for len(batch) > 0 && ctx.Err() == nil {
		got, err := api.ReadBlocks(ctx, d, hashes)
		if err != nil || len(got) == 0 || len(got) > len(batch) {
			got = make([][]byte, len(batch))
		}
		for i, data := range got {
			if int64(len(data)) != batch[i].entry.Size || api.HashBlock(data) != hashes[i] {
				data = nil
			}
			work <- exportWork{batch[i], data}
		}
		batch, hashes = batch[len(got):], hashes[len(got):]
	}
}

func (d exportResumeDrive) ReadBlocks(ctx context.Context, hashes []string) ([][]byte, error) {
	return api.ReadBlocks(ctx, d.Drive, hashes)
}
