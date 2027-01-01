package localdir

import (
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func TestSweepWhileCached(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, _ := newFS(t)
		cached := func(handles, lists int) {
			t.Helper()
			synctest.Wait()
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.handles) != handles || len(f.lists) != lists || (f.stop != nil) != (handles+lists > 0) {
				t.Fatalf("handles=%d lists=%d sweeping=%t, want %d handles and %d lists", len(f.handles), len(f.lists), f.stop != nil, handles, lists)
			}
		}
		cached(0, 0)
		names(t, f, fsys.Root, 10)
		time.Sleep(listAge)
		cached(0, 1)
		time.Sleep(listAge)
		cached(0, 0)

		a := file(t, f, fsys.Root, "a", "data")
		check(t, f.Open(ctx, a.Ino, false))
		time.Sleep(handleIdle + listAge)
		cached(1, 0)
		f.Release(ctx, a.Ino, false)
		time.Sleep(handleIdle)
		cached(1, 0)
		time.Sleep(listAge)
		cached(0, 0)

		check(t, f.use(a.Ino, false, func(file *os.File) error {
			time.Sleep(handleIdle + listAge)
			cached(1, 0)
			_, err := file.Stat()
			return err
		}))
		time.Sleep(listAge)
		cached(0, 0)

		names(t, f, fsys.Root, 10)
		cached(0, 1)
		check(t, f.Close())
		check(t, f.Close())
	})
}
