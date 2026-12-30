package bulk_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/bulk"
)

// Every initial query observes the same empty drive. Some replies arrive
// while a PUT is in progress and others arrive after it has finished.
type overlapping struct {
	api.Drive
	queries, puts atomic.Int32
	failFirst     bool
	loseAnswer    bool
}

func (d *overlapping) MissingBlocks(ctx context.Context, hashes []string) ([]string, error) {
	missing, err := d.Drive.MissingBlocks(ctx, hashes)
	if d.queries.Add(1)%2 == 0 {
		time.Sleep(3 * time.Second)
	} else {
		time.Sleep(time.Second)
	}
	return missing, err
}

func (d *overlapping) PutBlock(ctx context.Context, hash string, data []byte) error {
	n := d.puts.Add(1)
	time.Sleep(time.Second)
	if d.failFirst && n == 1 {
		return api.Errorf(api.CodeUnavailable, "try again")
	}
	err := d.Drive.PutBlock(ctx, hash, data)
	if d.loseAnswer && n == 1 {
		return &api.Error{Code: api.CodeUnavailable, Message: "lost answer", NoAnswer: true}
	}
	return err
}

func copies(n int, body string) map[string]string {
	files := map[string]string{}
	for i := range n {
		files[fmt.Sprintf("copy-%02d", i)] = body
	}
	return files
}

func TestOverlappingUploads(t *testing.T) {
	for _, tc := range []struct {
		name       string
		warm       bool
		failFirst  bool
		loseAnswer bool
		wantPuts   int32
	}{
		{name: "cold", wantPuts: 1},
		{name: "warm", warm: true},
		{name: "retry", failFirst: true, wantPuts: 2},
		{name: "lost answer", loseAnswer: true, wantPuts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				_, drive := open()
				d := &overlapping{Drive: drive, failFirst: tc.failFirst, loseAnswer: tc.loseAnswer}
				body := strings.Repeat("x", api.MaxInline+1)
				if tc.warm {
					data := []byte(body)
					if err := drive.PutBlock(t.Context(), api.HashBlock(data), data); err != nil {
						t.Fatal(err)
					}
				}
				files := copies(36, body)
				var last bulk.Progress
				result, err := bulk.Send(t.Context(), d, seq(files), bulk.Options{Progress: func(p bulk.Progress) {
					if p.Files == 0 && p.Bytes > int64(len(body)) {
						t.Errorf("counted a shared block twice before commit: %+v", p)
					}
					last = p
				}})
				if err != nil || result.Files != len(files) || result.Bytes != total(files) || last.Bytes != result.Bytes || last.Files != result.Files {
					t.Fatalf("result %+v, progress %+v, error %v", result, last, err)
				}
				if got := d.puts.Load(); got != tc.wantPuts {
					t.Errorf("PUTs = %d, want %d", got, tc.wantPuts)
				}
				if got := d.queries.Load(); int(got) >= len(files) {
					t.Errorf("asked about the same block %d times", got)
				}
				onDrive(t, drive, files)
			})
		})
	}
}

// The first PUT can be acknowledged and then lost. The real
// in-memory drive will reject any commit relying on that missing block.
type unreliableBlocks struct {
	api.Drive
	drop    bool
	puts    atomic.Int32
	commits []api.CommitRequest
}

func (d *unreliableBlocks) PutBlock(ctx context.Context, hash string, data []byte) error {
	if d.puts.Add(1) == 1 {
		if d.drop {
			return nil
		}
	}
	return d.Drive.PutBlock(ctx, hash, data)
}

func (d *unreliableBlocks) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	d.commits = append(d.commits, req)
	return d.Drive.Commit(ctx, req)
}

func TestRepeatedContentAtCommit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		size   int
		drop   bool
		puts   int32
		inline bool
	}{
		{name: "tiny", size: 100, inline: true},
		{name: "inline", size: api.MaxInline, inline: true},
		{name: "large block lost", size: api.MaxInline + 1, drop: true, puts: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, drive := open()
			d := &unreliableBlocks{Drive: drive, drop: tc.drop}
			files := copies(8, strings.Repeat("b", tc.size))
			result, err := bulk.Send(t.Context(), d, seq(files), bulk.Options{Commits: 1})
			if err != nil || result.Files != len(files) || result.Bytes != total(files) || d.puts.Load() != tc.puts {
				t.Fatalf("result %+v, PUTs %d, error %v", result, d.puts.Load(), err)
			}
			if tc.drop && (len(d.commits) != 2 || d.commits[0].Key == d.commits[1].Key) {
				t.Fatal("expected a new commit after the block was lost")
			}
			for _, op := range d.commits[len(d.commits)-1].Ops {
				if (len(op.Content.Inline) > 0) != tc.inline {
					t.Errorf("%s had %d inline bytes", op.Path, len(op.Content.Inline))
				}
			}
			onDrive(t, drive, files)
		})
	}
}

// A reviewer needs to open any file in the hold before approving it.
func TestRepeatedInlineFilesCanBeReviewed(t *testing.T) {
	mem := apitest.NewMem("team")
	owner := mem.Open(apitest.Grant{Actor: api.Actor{User: "u", Kind: api.DeviceToken}, Owner: true})
	bot := mem.Open(apitest.Grant{Actor: api.Actor{User: "u", Kind: api.AgentToken}})
	ctx := t.Context()
	if _, err := owner.SetRules(ctx, api.Rules{Rules: []api.Rule{{ID: "ask-first"}}}); err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("x", api.MaxInline)
	files := copies(8, body)
	_, err := bulk.Send(ctx, bot, seq(files), bulk.Options{})
	var held *api.Error
	if !errors.As(err, &held) || held.Code != api.CodeHeld {
		t.Fatalf("expected approval, got %v", err)
	}
	detail, err := owner.Held(ctx, held.Hold)
	if err != nil || len(detail.Commits) != 1 || len(detail.Commits[0].Ops) != len(files) {
		t.Fatalf("held commits %d, error %v", len(detail.Commits), err)
	}
	for _, op := range detail.Commits[0].Ops {
		if string(op.Content.Inline) != body {
			t.Fatalf("%s missing held content", op.Path)
		}
	}
	if _, err := owner.SettleHold(ctx, held.Hold, true, detail.Mark); err != nil {
		t.Fatal(err)
	}
	onDrive(t, owner, files)
}

func TestSharedPrefixWithDifferentTails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, drive := open()
		d := &overlapping{Drive: drive}
		prefix := strings.Repeat("p", api.BlockSize)
		files := map[string]string{"a": prefix + "a", "b": prefix + "b"}
		result, err := bulk.Send(t.Context(), d, seq(files), bulk.Options{})
		if err != nil || result.Files != len(files) || d.puts.Load() != 3 {
			t.Fatalf("result %+v, PUTs %d, error %v", result, d.puts.Load(), err)
		}
		onDrive(t, drive, files)
	})
}

type blockedUpload struct {
	api.Drive
	started chan struct{}
	puts    atomic.Int32
}

func (d *blockedUpload) PutBlock(ctx context.Context, _ string, _ []byte) error {
	if d.puts.Add(1) == 1 {
		close(d.started)
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestCancelSharedUpload(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, drive := open()
		d := &blockedUpload{Drive: drive, started: make(chan struct{})}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			files := copies(8, strings.Repeat("b", api.MaxInline+1))
			_, err := bulk.Send(ctx, d, seq(files), bulk.Options{})
			done <- err
		}()
		<-d.started
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) || d.puts.Load() != 1 {
			t.Fatalf("PUTs %d, error %v", d.puts.Load(), err)
		}
	})
}
