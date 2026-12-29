package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func TestExecutableWhileBatchIsPrepared(t *testing.T) {
	t.Parallel()
	m := apitest.NewMem("team")
	b := newRig(t, m, "bob")
	b.do(b.save("first", "0123456789\n"))
	b.flush()
	h := &hook{Drive: m.Open(apitest.Grant{Actor: actor("ada")})}
	a := &rig{t: t, name: "ada", dir: t.TempDir()}
	a.drive = &flaky{name: "ada", Drive: h}
	a.open()
	defer func() { a.fs.Close() }()
	first, err := a.walk("first")
	a.do(err)
	a.drive.partition(true)
	a.do(a.fs.Write(bg, first, []byte("ab"), 2))
	script, err := a.fs.Create(bg, fsys.Root, "run.sh", 0o644, true)
	a.do(err)
	a.do(a.fs.Write(bg, script.Ino, []byte("#!/bin/sh\n"), 0))
	var together bool
	a.drive.ops = func(req api.CommitRequest) { together = together || len(req.Ops) == 2 }
	h.do = func() {
		mode := uint32(0o755)
		if _, err := a.fs.Setattr(bg, script.Ino, fsys.SetAttr{Mode: &mode}); err != nil {
			t.Error(err)
		}
	}
	h.armed.Store(true)
	a.drive.partition(false)
	a.flush()
	a.do(a.fs.Close())
	if h.armed.Load() || !together {
		t.Fatal("setup: the mode did not change while both files were prepared")
	}
	e, err := m.Open(apitest.Grant{Actor: actor("reader")}).Stat(bg, "run.sh")
	a.do(err)
	if !e.Exec {
		t.Error("nothing is left to send, but the server does not have run.sh as executable")
	}
	a.open()
	attr, err := a.fs.Getattr(bg, script.Ino)
	a.do(err)
	if attr.Mode&0o100 == 0 {
		t.Errorf("run.sh has mode %o after a restart", attr.Mode)
	}
}
