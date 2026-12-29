package vfs

import (
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestSaveAfterFailedWriteDuringCommit(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	gate := make(chan struct{})
	a.drive.mu.Lock()
	a.drive.hold = gate
	a.drive.mu.Unlock()
	a.do(a.save("notes", "first"))
	ino, err := a.walk("notes")
	a.do(err)
	a.waitFor("commit", func() bool { return a.drive.held.Load() > 0 })
	a.disk(1 << 20)
	if err := a.fs.Write(bg, ino, []byte(" more"), 5); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("write to a full disk: %v", err)
	}
	a.disk(1 << 30)
	a.drive.mu.Lock()
	a.drive.hold = nil
	a.drive.mu.Unlock()
	close(gate)
	a.waitFor("answer", func() bool { return a.fs.Status().Unsent == 0 })

	a.fs.mu.Lock()
	a.fs.nodes[ino].tornAt = time.Now().Add(-2 * tornTime)
	a.fs.mu.Unlock()
	a.drive.partition(true)
	a.do(a.save("notes", "second"))
	if got, err := a.read("notes"); err != nil || got != "second" {
		t.Fatalf("before the restart: %q, %v", got, err)
	}
	a.do(a.fs.Close())
	a.open()
	if got, err := a.read("notes"); err != nil || got != "second" {
		t.Errorf("after the restart: %q, %v", got, err)
	}
	a.drive.partition(false)
	a.flush()
	equal(t, "server", server(t, m), map[string]string{"notes": "second"})
	if got := kinds(history(t, m, "notes")); got != "put put" {
		t.Errorf("history after recovery: %s", got)
	}
}
