package vfs

import (
	"bytes"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func TestSlowSyncDuringExport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := apitest.NewMem("team")
		a := newRig(t, m, "ada")
		const name = "export.mp4"
		file, err := a.fs.Create(bg, fsys.Root, name, 0o644, true)
		a.do(err)
		chunk := bytes.Repeat([]byte("x"), 100_000)
		for i := range 7 {
			if i > 0 {
				time.Sleep(250 * time.Millisecond)
			}
			a.do(a.fs.Write(bg, file.Ino, chunk, int64(i*len(chunk))))
		}

		// Hold the journal's only connection so Sync has to wait for the disk.
		conn, err := a.fs.journal.db.Conn(bg)
		a.do(err)
		done := make(chan error, 1)
		go func() { done <- a.fs.Sync(bg, file.Ino) }()
		synctest.Wait()
		time.Sleep(time.Second)
		a.do(conn.Close())
		a.do(<-done)
		time.Sleep(250 * time.Millisecond)
		if got := server(t, m); len(got) != 0 {
			t.Fatalf("sent %d bytes before the next write", len(got[name]))
		}

		a.do(a.fs.Write(bg, file.Ino, chunk, int64(7*len(chunk))))
		a.do(a.fs.Sync(bg, file.Ino))
		a.waitFor("the complete export", func() bool { return len(server(t, m)[name]) == 8*len(chunk) })
		if got := len(history(t, m, name)); got != 1 {
			t.Fatalf("the export made %d revisions", got)
		}
	})
}

func TestTruncateInSameTickAsSync(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := apitest.NewMem("team")
		a := newRig(t, m, "ada")
		const name = "notes.txt"
		a.do(a.save(name, "first"))
		ino, err := a.walk(name)
		a.do(err)
		// The editor starts its next save before the clock advances.
		zero := int64(0)
		_, err = a.fs.Setattr(bg, ino, fsys.SetAttr{Size: &zero})
		a.do(err)
		time.Sleep(quietBlank / 2)
		synctest.Wait()
		if got := server(t, m); len(got) != 0 {
			t.Fatalf("sent the empty file before the next write: %v", got)
		}

		a.do(a.fs.Write(bg, ino, []byte("second"), 0))
		a.do(a.fs.Sync(bg, ino))
		a.waitFor("completed save", func() bool { return server(t, m)[name] == "second" })
		if got := len(history(t, m, name)); got != 1 {
			t.Fatalf("got %d revisions, want one", got)
		}
	})
}
