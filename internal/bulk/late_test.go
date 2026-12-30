package bulk_test

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/bulk"
)

type latePresence struct {
	api.Drive
	probes, first atomic.Int32
}

func (d *latePresence) MissingBlocks(ctx context.Context, hashes []string) ([]string, error) {
	switch d.probes.Add(1) {
	case 1:
		return nil, nil
	case 2:
		// The answer was true when the request started, but is old
		// by the time the first commit reports that the block is gone.
		time.Sleep(time.Second)
		return nil, nil
	}
	return d.Drive.MissingBlocks(ctx, hashes)
}

func (d *latePresence) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if req.Ops[0].Path == "first" && d.first.Add(1) == 1 {
		time.Sleep(1500 * time.Millisecond)
	}
	return d.Drive.Commit(ctx, req)
}

func TestMissingRetryChecksAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, drive := open()
		d := &latePresence{Drive: drive}
		body := strings.Repeat("p", api.MaxInline+1)
		files := func(yield func(bulk.File, error) bool) {
			if !yield(held("first", body), nil) {
				return
			}
			time.Sleep(time.Second)
			if !yield(held("other", "ok"), nil) {
				return
			}
			time.Sleep(time.Second)
			yield(held("last", body), nil)
		}
		result, err := bulk.Send(t.Context(), d, files, bulk.Options{MaxOps: 1, Commits: 1})
		t.Logf("probes=%d files=%d refused=%d error=%v", d.probes.Load(), result.Files, len(result.Refused), err)
		if err != nil || result.Files != 3 || len(result.Refused) != 0 {
			t.Fatalf("retry used a stale lookup: %+v", result.Refused)
		}
		onDrive(t, drive, map[string]string{"first": body, "other": "ok", "last": body})
	})
}
