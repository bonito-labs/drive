package vfs

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestAppendLogSyncDuringPlan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const name = "events.jsonl"
		const rows = "0\n1\n"
		m := apitest.NewMem("team")
		b := newRig(t, m, "bob")
		f := b.fs
		f.opt.AppendLogs = []string{name}
		b.do(b.save(name, "0\n"))
		b.flush()
		ino, err := b.walk(name)
		b.do(err)
		func() {
			f.order.Lock()
			defer f.order.Unlock()
			b.do(f.Write(bg, ino, []byte("1\n"), 2))
			b.do(f.Sync(bg, ino))
			f.mu.Lock()
			n := f.nodes[ino]
			n.wrote = time.Now().Add(-quietSave) // the first append is due
			n.signal = n.wrote
			items := f.plan([]*node{n})
			f.mu.Unlock()
			if len(items) != 1 {
				t.Fatal("expected a planned save")
			}
			// A stable NFS write syncs each chunk, even within a row.
			b.do(f.Write(bg, ino, []byte("["), int64(len(rows))))
			b.do(f.Sync(bg, ino))
			got, err := f.fill(bg, items)
			b.do(err)
			if len(got) != 0 {
				b.do(f.commit(bg, got))
			}
			b.do(f.Write(bg, ino, []byte("2]\n"), int64(len(rows)+1)))
			b.do(f.Sync(bg, ino))
		}()
		b.waitFor("complete log", func() bool { return server(t, m)[name] == rows+"[2]\n" })
		if got := len(history(t, m, name)); got != 2 {
			t.Fatalf("got %d revisions, want only the seed and complete log", got)
		}
	})
}

func TestAppendLogStableWriterAtMaxOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const name = "events.jsonl"
		m := apitest.NewMem("team")
		b := newRig(t, m, "bob")
		b.fs.opt.AppendLogs = []string{name}
		b.do(b.save(name, "0\n"))
		b.flush()
		ino, err := b.walk(name)
		b.do(err)
		time.Sleep(2 * quietSave)
		b.do(b.fs.Write(bg, ino, []byte("1\n"), 2))
		b.do(b.fs.Sync(bg, ino))
		time.Sleep(quietQuick / 2)
		b.do(b.fs.Write(bg, ino, []byte("2\n"), 4))
		b.do(b.fs.Sync(bg, ino))
		b.age(ino) // reach maxOpen before the next stable write
		synctest.Wait()
		if got := server(t, m)[name]; got != "0\n1\n2\n" {
			t.Fatalf("drive at maxOpen: %q", got)
		}
	})
}
