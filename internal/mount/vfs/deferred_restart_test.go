package vfs

import (
	"errors"
	"syscall"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestRestartDuringReadKeepsNewRevision(t *testing.T) {
	t.Parallel()
	const remote = "second revision"
	for _, tc := range []struct {
		name                  string
		offline, cached, edit bool
	}{
		{name: "connected"},
		{name: "cached offline", offline: true, cached: true},
		{name: "uncached offline", offline: true},
		{name: "unsent local save", offline: true, edit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := apitest.NewMem("team")
			a := newRig(t, m, "ada")
			a.do(a.save("doc", "first"))
			a.flush()
			b := newRig(t, m, "bob")
			if tc.cached {
				b.do(b.save("another", remote))
				b.flush()
				a.waitRead("another", remote)
			}
			ino, err := a.walk("doc")
			a.do(err)
			// A read of the old bytes is still outstanding when the change arrives.
			a.fs.mu.Lock()
			a.fs.nodes[ino].readers++
			a.fs.mu.Unlock()
			b.do(b.save("doc", remote))
			b.flush()
			seq := b.seq(m)
			a.waitFor("deferred update", func() bool {
				a.fs.mu.Lock()
				defer a.fs.mu.Unlock()
				n := a.fs.nodes[ino]
				return a.fs.late[ino] == n && a.fs.seq == seq && !n.Dirty && n.File != ""
			})
			a.drive.partition(tc.offline)
			want := remote
			if tc.edit {
				want = "unsent edit"
				a.do(a.save("doc", want))
			}
			a.do(a.fs.journal.flush(false))
			a.crash()
			a.open()
			if !tc.offline {
				a.waitFor("reconnect", a.fs.current.Load)
			}
			attr, err := a.fs.Getattr(bg, ino)
			a.do(err)
			if attr.Size != int64(len(want)) {
				t.Errorf("reopened at revision %d with size %d, want %d", a.fs.Seq(), attr.Size, len(want))
			}
			got, err := a.read("doc")
			if tc.offline && !tc.cached && !tc.edit {
				if !errors.Is(err, syscall.EIO) || got != "" {
					t.Fatalf("read uncached revision offline: %q, %v", got, err)
				}
				a.drive.partition(false)
				a.waitRead("doc", remote)
				return
			}
			if err != nil || got != want {
				t.Fatalf("reopened at revision %d but read %q, %v, want %q", a.fs.Seq(), got, err, want)
			}
		})
	}
}
