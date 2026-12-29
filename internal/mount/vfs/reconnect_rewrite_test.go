package vfs

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func TestRewriteWhileReconnecting(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		peer, empty, overwrite bool
	}{
		{name: "rewrite"},
		{name: "in place", overwrite: true},
		{name: "peer edit", peer: true},
		{name: "deliberate truncate", empty: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const path = "notes.txt"
				m := apitest.NewMem("team")
				a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
				b.do(b.save(path, "seed"))
				a.waitRead(path, "seed")
				a.drive.partition(true)
				a.waitFor("offline", func() bool { return !a.fs.current.Load() })
				a.do(a.save(path, "EDIT"))
				before := "seed"
				if tc.peer {
					before = "PEER"
					b.do(b.save(path, before))
				}
				// This draft has been idle offline, not continuously written.
				time.Sleep(maxOpen + time.Second)
				ino, err := a.walk(path)
				a.do(err)
				a.do(a.fs.Open(bg, ino, true))
				if tc.overwrite {
					a.do(a.fs.Write(bg, ino, []byte("NE"), 0))
				} else {
					zero := int64(0)
					_, err = a.fs.Setattr(bg, ino, fsys.SetAttr{Size: &zero})
					a.do(err)
				}
				// Resume the feed between the two parts of the save.
				a.drive.partition(false)
				nudge(a.fs.prod)
				synctest.Wait()
				if !a.fs.current.Load() {
					t.Fatal("writer did not reconnect")
				}
				time.Sleep(quietBlank / 2)
				synctest.Wait()
				if got := server(t, m); len(got) != 1 || got[path] != before {
					t.Errorf("drive before the save finished: %q, want only %q", got, before)
				}
				want := ""
				if !tc.empty {
					want = "NEXT"
					if tc.overwrite {
						a.do(a.fs.Write(bg, ino, []byte("XT"), 2))
					} else {
						a.do(a.fs.Write(bg, ino, []byte(want), 0))
					}
				}
				a.fs.Release(bg, ino, true)
				a.waitFor("completed save", func() bool { return a.fs.Status().Unsent == 0 })
				expected := map[string]string{path: want}
				if tc.peer {
					expected[path] = before
					conflicts := a.fs.Status().Conflicts
					if len(conflicts) != 1 {
						t.Fatalf("conflicts %q, drive %q", conflicts, server(t, m))
					}
					expected[conflicts[0]] = want
					if got := len(history(t, m, conflicts[0])); got != 1 {
						t.Errorf("got %d revisions of conflict copy, want 1", got)
					}
				}
				equal(t, "drive", server(t, m), expected)
				equal(t, "writer", a.tree(), expected)
				if got := len(history(t, m, path)); got != 2 {
					t.Errorf("got %d revisions at original name, want 2", got)
				}
			})
		})
	}
}
