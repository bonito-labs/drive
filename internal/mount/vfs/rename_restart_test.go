package vfs

import (
	"errors"
	"syscall"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestIncompleteSaveCannotReplaceOfflineEdit(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.drive.partition(true)
	a.do(a.save("notes.txt", "saved offline"))
	a.do(a.save("notes.txt.tmp", "new"))
	ino, err := a.walk("notes.txt.tmp")
	a.do(err)
	a.disk(1 << 20)
	if err := a.fs.Write(bg, ino, []byte(" text"), 3); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("write to a full disk: %v", err)
	}
	if err := a.move("notes.txt.tmp", "notes.txt"); !errors.Is(err, syscall.EIO) {
		t.Errorf("replacing the original with a partial save: %v", err)
	}

	// Let the journal record which part to retry before losing the process.
	a.do(a.fs.journal.flush(false))
	a.crash()
	a.open()
	if got, err := a.read("notes.txt"); err != nil || got != "saved offline" {
		t.Fatalf("after restart: %q, %v", got, err)
	}
	if err := a.move("notes.txt.tmp", "notes.txt"); !errors.Is(err, syscall.EIO) {
		t.Fatalf("replacing the original after restart: %v", err)
	}
	a.do(a.move("notes.txt.tmp", "recovered.tmp"))
	ino, err = a.walk("recovered.tmp")
	a.do(err)
	a.do(a.fs.Write(bg, ino, []byte(" text"), 3))
	a.do(a.move("recovered.tmp", "notes.txt"))
	a.drive.partition(false)
	a.flush()
	equal(t, "server", server(t, m), map[string]string{"notes.txt": "new text"})
}
