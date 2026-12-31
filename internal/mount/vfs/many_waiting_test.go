package vfs

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// seedBig puts files in the folder big from another computer.
func seedBig(t *testing.T, m *apitest.Mem, files int) {
	t.Helper()
	d := m.Open(apitest.Grant{Actor: actor("bob")})
	for i := 0; i < files; {
		req := api.CommitRequest{Key: api.NewKey()}
		for ; i < files && len(req.Ops) < maxCommitOps; i++ {
			req.Ops = append(req.Ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("big/f%05d", i), Content: &api.Content{Size: 1, Inline: []byte("x")}})
		}
		if _, err := d.Commit(bg, req); err != nil {
			t.Fatal(err)
		}
	}
}

// Deletes wait until the last one is done. The work for one more must not grow
// with how many wait already.
func TestDeleteCostWithManyWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const files, sample = 2000, 100
		m := apitest.NewMem("team")
		seedBig(t, m, files)
		a := newRig(t, m, "ada")
		dir, err := a.walk("big")
		a.do(err)
		next := 0
		remove := func(count int) (bytes uint64) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			for range count {
				a.do(a.fs.Remove(bg, dir, fmt.Sprintf("f%05d", next)))
				next++
				synctest.Wait() // the pusher is done with it
			}
			runtime.ReadMemStats(&after)
			return (after.TotalAlloc - before.TotalAlloc) / uint64(count)
		}
		few := remove(sample)
		remove(files - 2*sample)
		many := remove(sample)
		t.Logf("%d bytes for a delete while few wait, %d while many do", few, many)
		if many > few+16<<10 {
			t.Errorf("a delete takes %d bytes while few wait and %d while %d do", few, many, files-sample)
		}
	})
}

// commitTimes notes when each file was sent.
type commitTimes struct {
	api.Drive
	mu   sync.Mutex
	sent map[string]time.Time
}

func (d *commitTimes) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	d.mu.Lock()
	for _, op := range req.Ops {
		d.sent[op.Path] = time.Now()
	}
	d.mu.Unlock()
	return d.Drive.Commit(ctx, req)
}

// A save goes out at its own time, whatever else waits or still comes in.
func TestSaveWithManyWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const files = 500
		m := apitest.NewMem("team")
		seedBig(t, m, files)
		times := &commitTimes{Drive: m.Open(apitest.Grant{Actor: actor("ada")}), sent: map[string]time.Time{}}
		a := &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: times}}
		a.open()
		t.Cleanup(func() { a.fs.Close() })
		dir, err := a.walk("big")
		a.do(err)
		saved := map[string]time.Time{}
		for i := range files {
			a.do(a.fs.Remove(bg, dir, fmt.Sprintf("f%05d", i)))
			if i%100 == 50 {
				name := fmt.Sprintf("note%d.txt", i)
				a.do(a.save(name, "text"))
				saved[name] = time.Now()
			}
			time.Sleep(time.Millisecond)
		}
		synctest.Wait()
		times.mu.Lock()
		defer times.mu.Unlock()
		for name, at := range saved {
			if took := times.sent[name].Sub(at); took != quietQuick {
				t.Errorf("%s was sent after %v, want %v", name, took, quietQuick)
			}
		}
	})
}
