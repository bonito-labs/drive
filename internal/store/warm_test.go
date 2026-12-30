package store

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/bulk"
)

type snapshotFile struct{ io.ReaderAt }

func (snapshotFile) Close() error { return nil }

func TestBulkWarmBlockGoesAway(t *testing.T) {
	for _, moved := range []bool{true, false} {
		scenario := "prior-upload-expires"
		if moved {
			scenario = "owner-moves-file"
		}
		t.Run(scenario, func(t *testing.T) {
			when := clock{at: time.Now().UTC()}
			s, account, owner := owned(t, t.TempDir(), when.now)
			defer s.Close()
			data := bytes.Repeat([]byte("x"), api.MaxInline+1)
			hash := api.HashBlock(data)
			for i := range 2 {
				save(t, owner, fmt.Sprintf("team/existing-%d", i), 0, text("older"))
			}
			var d api.Drive = owner
			var visible api.Entry
			if moved {
				visible = save(t, owner, "team/source", 0, send(t, owner, data))
				_, d = agent(t, account, owner, "team", 0)
			} else {
				if err := d.PutBlock(t.Context(), hash, data); err != nil {
					t.Fatal(err)
				}
				when.add(uploadLife - time.Minute)
			}
			available, err := d.MissingBlocks(t.Context(), []string{hash})
			if err != nil || len(available) != 0 {
				t.Fatal("block should already be visible", available, err)
			}
			var opened atomic.Int32
			file := func(path string, body []byte) bulk.File {
				return bulk.File{Path: path, Size: int64(len(body)), Open: func() (bulk.Source, error) {
					if path == "team/new" && opened.Add(1) > 1 {
						return nil, os.ErrNotExist
					}
					return snapshotFile{bytes.NewReader(body)}, nil
				}}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			defer cancel()
			done := make(chan struct{}, 2)
			progress := func(p bulk.Progress) {
				if p.Refused > 0 && p.Refused <= 2 && p.Files == 0 {
					select {
					case done <- struct{}{}:
					default:
					}
				}
			}
			files := func(yield func(bulk.File, error) bool) {
				// With MaxOps=1 the next item makes the current batch leave.
				for i := range 2 {
					if !yield(file(fmt.Sprintf("team/existing-%d", i), data), nil) {
						return
					}
				}
				select {
				case <-done:
				case <-ctx.Done():
					return
				}
				if !yield(file("team/barrier", []byte("ok")), nil) {
					return
				}
				select {
				case <-done:
				case <-ctx.Done():
					return
				}
				if moved {
					_, err := owner.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMove, ID: visible.ID, Base: visible.Rev, To: "archive"}}})
					if err != nil {
						yield(bulk.File{}, err)
						return
					}
				} else {
					when.add(2 * time.Minute)
					if _, err := s.Clean(ctx); err != nil {
						yield(bulk.File{}, err)
						return
					}
				}
				if missing, err := d.MissingBlocks(ctx, []string{hash}); err != nil || len(missing) != 1 {
					yield(bulk.File{}, fmt.Errorf("block must be missing now: %v, %v", missing, err))
					return
				}
				yield(file("team/new", data), nil)
			}
			result, err := bulk.Send(ctx, d, files, bulk.Options{MaxOps: 1, Commits: 1, Progress: progress})
			t.Logf("new opened %d times, files=%d refused=%d, error=%v", opened.Load(), result.Files, len(result.Refused), err)
			if err != nil || result.Files != 2 || len(result.Refused) != 2 || opened.Load() != 1 {
				t.Fatalf("new file should upload on the first read: %+v", result.Refused)
			}
			if _, err := d.Stat(ctx, "team/new"); err != nil {
				t.Fatal(err)
			}
		})
	}
}
