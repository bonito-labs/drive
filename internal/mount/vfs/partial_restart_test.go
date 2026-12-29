package vfs

import (
	"errors"
	"syscall"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestRestartAfterPartialUpload(t *testing.T) {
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
	a.crash()
	a.open()

	if err := a.move("report.tmp", "report"); !errors.Is(err, syscall.EIO) {
		t.Errorf("replacing the original after a restart: %v", err)
	}
	equal(t, "offline after restart", a.tree(), map[string]string{"report": "only copy", "report.tmp": "first"})
	a.do(a.fs.Write(bg, ino, []byte(" and"), 5))
	if err := a.move("report.tmp", "report"); !errors.Is(err, syscall.EIO) {
		t.Fatalf("replacing the original with a partial retry: %v", err)
	}
	a.do(a.fs.Write(bg, ino, []byte(" second"), 9))
	a.do(a.move("report.tmp", "report"))
	a.drive.partition(false)
	a.flush()
	equal(t, "server", server(t, m), map[string]string{"report": "first and second"})
}
