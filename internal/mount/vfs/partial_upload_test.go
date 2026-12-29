package vfs

import (
	"errors"
	"syscall"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestPartialUploadCannotReplaceOfflineEdit(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	a := newRig(t, m, "ada")
	a.do(a.save("report.tmp", "first"))
	a.flush()
	a.drive.partition(true)
	a.do(a.save("report", "only copy"))
	ino, err := a.walk("report.tmp")
	a.do(err)
	a.disk(1 << 20)
	if err := a.fs.Write(bg, ino, []byte(" and second"), 5); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("write to a full disk: %v", err)
	}
	if err := a.move("report.tmp", "report"); !errors.Is(err, syscall.EIO) {
		t.Errorf("replaced the original after a failed append: %v", err)
	}
	if got, err := a.read("report"); err != nil || got != "only copy" {
		t.Fatalf("lost offline work: %q %v", got, err)
	}
	a.disk(1 << 30)
	a.do(a.fs.Write(bg, ino, []byte(" and second"), 5))
	a.do(a.move("report.tmp", "report"))
	a.drive.partition(false)
	a.flush()
	equal(t, "server", server(t, m), map[string]string{"report": "first and second"})
}
