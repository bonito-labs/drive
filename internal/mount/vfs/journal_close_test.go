package vfs

import (
	"errors"
	"slices"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestCloseDuringFailedJournalWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := apitest.NewMem("team")
		a := newRig(t, m, "ada")
		a.waitFor("online", a.fs.current.Load)
		a.do(a.save("pending", "pending bytes"))
		synctest.Wait()
		ino, err := a.walk("pending")
		a.do(err)

		// Hold the only connection so a batch is already in flight when
		// the push worker queues its own update and waits for it to flush.
		j := a.fs.journal
		conn, err := j.db.Conn(bg)
		a.do(err)
		defer conn.Close()
		_, err = conn.ExecContext(bg, "CREATE TEMP TRIGGER fail BEFORE INSERT ON nodes BEGIN SELECT RAISE(ABORT,'failed save'); END")
		a.do(err)
		a.fs.mu.Lock()
		a.fs.save(a.fs.nodes[ino])
		a.fs.mu.Unlock()
		synctest.Wait()
		a.waitFor("push", func() bool {
			a.fs.mu.Lock()
			defer a.fs.mu.Unlock()
			return a.fs.flight != nil
		})
		done := make(chan error, 1)
		go func() { done <- a.fs.Close() }()
		synctest.Wait()
		a.do(conn.Close())
		synctest.Wait()

		select {
		case err = <-done:
		default:
			t.Error("close stalled after the first journal write failed")
			j.cond.Broadcast() // let the blocked writer finish before cleanup
			err = <-done
		}
		a.fs = nil
		if !errors.Is(err, syscall.EIO) {
			t.Fatalf("close returned %v, want a journal error", err)
		}
		equal(t, "drive before reopening", server(t, m), map[string]string{})
		if paths, err := Waiting(a.dir); err != nil || !slices.Equal(paths, []string{"pending"}) {
			t.Fatalf("pending after close: %q, %v", paths, err)
		}
		a.open()
		a.flush()
		equal(t, "drive after reopening", server(t, m), map[string]string{"pending": "pending bytes"})
	})
}
