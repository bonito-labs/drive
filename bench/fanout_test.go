//go:build unix

package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestNegativeStreamsRejectedBeforeOpeningTarget(t *testing.T) {
	var out, stderr bytes.Buffer
	status := run(t.Context(), []string{"-streams", "-1", "-target", "invalid"}, &out, &stderr)
	if status != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), "-streams") {
		t.Fatalf("exit %d, stdout %q, stderr %q", status, out.String(), stderr.String())
	}
}

// silentFanout cancels on a chosen write and never announces any commits.
type silentFanout struct {
	memTarget
	memDrive
	api.Drive
	cancelOn   string
	cancel     context.CancelFunc
	canceledAt time.Time
	finished   chan struct{}
}

func (d *silentFanout) newDrive(context.Context) (drive, error) { return d, nil }
func (d *silentFanout) open(context.Context) (api.Drive, error) { return d, nil }

func (d *silentFanout) Watch(ctx context.Context, after int64) (<-chan int64, error) {
	seqs := make(chan int64)
	context.AfterFunc(ctx, func() { close(seqs) })
	return seqs, nil
}

func (d *silentFanout) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if req.Ops[0].Path == d.cancelOn {
		d.canceledAt = time.Now()
		d.cancel()
		time.Sleep(time.Millisecond) // the write is still in flight when cancellation arrives
		close(d.finished)
	}
	return api.CommitResult{Seq: 1}, nil
}

func TestFanoutCancellation(t *testing.T) {
	for _, path := range []string{"warm0", "f0", "end"} {
		t.Run(path, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				d := &silentFanout{cancelOn: path, cancel: cancel, finished: make(chan struct{})}
				e := &env{ctx: ctx, target: d, mem: true, quick: true, streams: 1}
				r := &Result{Params: map[string]any{}, Metrics: map[string]Metric{}}
				if err := fanout(e, r); !errors.Is(err, context.Canceled) {
					t.Fatalf("fanout returned %v, want context.Canceled", err)
				}
				select {
				case <-d.finished:
				default:
					t.Fatal("fanout returned with a write still in flight")
				}
				if delay := time.Since(d.canceledAt); delay > 100*time.Millisecond {
					t.Fatalf("fanout returned %v after cancellation", delay)
				}
			})
		})
	}
}
