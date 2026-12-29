package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

// Someone undoes an edit that the server merges with the edit of another.
func TestUndoOfAMergedSave(t *testing.T) {
	t.Parallel()
	const was, edit = "1\n2\n3\n4\n5\n", "bob\n2\n3\n4\n5\n"
	for _, c := range []struct {
		name string
		late bool   // the undo comes after the answer
		more string // what ada writes before that
	}{
		{"on its way", false, ""},
		{"after the answer", true, ""},
		{"after another edit of the line", true, "bob and ada\n2\n3\n4\nada\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := apitest.NewMem("team")
			a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
			a.do(a.save("doc.txt", was))
			b.waitRead("doc.txt", was)
			a.flush()
			b.drive.partition(true)
			b.do(b.save("doc.txt", edit))
			a.do(a.save("doc.txt", "1\n2\n3\n4\nada\n"))
			a.flush()
			gate := make(chan struct{})
			hold := func(gate chan struct{}) {
				b.drive.mu.Lock()
				defer b.drive.mu.Unlock()
				b.drive.hold = gate
			}
			hold(gate)
			b.drive.partition(false)
			b.waitFor("the commit", func() bool { return b.drive.held.Load() > 0 })
			hold(nil)
			if !c.late {
				b.do(b.save("doc.txt", was))
			}
			close(gate)
			if c.late {
				b.flush()
				if c.more != "" {
					a.waitRead("doc.txt", "bob\n2\n3\n4\nada\n")
					a.do(a.save("doc.txt", c.more))
					a.flush()
					b.waitFor("the news", func() bool { return b.fs.Seq() == b.seq(m) })
				}
				b.do(b.save("doc.txt", was))
			}
			b.flush()
			if c.more != "" {
				got := server(t, m)
				if len(got) != 2 || got["doc.txt"] != c.more {
					t.Fatalf("server: %q", got)
				}
				for name, text := range got {
					if name != "doc.txt" && text != was {
						t.Fatalf("server: %q", got)
					}
				}
				return
			}
			equal(t, "server", server(t, m), map[string]string{"doc.txt": "1\n2\n3\n4\nada\n"})

			// Bob goes on from the text on the screen, which has nothing of Ada.
			b.do(b.save("doc.txt", "1\n2\nmore\n4\n5\n"))
			b.flush()
			want := map[string]string{"doc.txt": "1\n2\nmore\n4\nada\n"}
			equal(t, "server", server(t, m), want)
			equal(t, "mount", b.tree(), want)
		})
	}
}

// A program goes on from its own edit, which the server merged meanwhile. What
// it added before is not new a second time.
func TestSaveAfterAMergedSave(t *testing.T) {
	t.Parallel()
	const (
		was   = "2026-12-26 10:00:00 start\n"
		ada   = "2026-12-26 10:00:01 ada built it\n"
		bob   = "2026-12-26 10:00:02 bob tried it\n"
		later = "2026-12-26 10:00:03 bob shipped it\n"
		other = "2026-12-26 10:00:04 eve looked\n"
	)
	for _, c := range []struct {
		name, next string
		late       bool
		want       string
	}{
		{"on its way", was + bob + later, false, was + ada + bob + later},
		{"after the answer", was + bob + later, true, was + ada + bob + later},
		{"by a program that never saw it", was + other, true, was + ada + bob + other},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := apitest.NewMem("team")
			a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
			a.do(a.save("log.txt", was))
			b.waitRead("log.txt", was)
			a.flush()
			b.drive.partition(true)
			b.do(b.save("log.txt", was+bob))
			a.do(a.save("log.txt", was+ada))
			a.flush()
			gate := make(chan struct{})
			hold := func(gate chan struct{}) {
				b.drive.mu.Lock()
				defer b.drive.mu.Unlock()
				b.drive.hold = gate
			}
			hold(gate)
			b.drive.partition(false)
			b.waitFor("the commit", func() bool { return b.drive.held.Load() > 0 })
			hold(nil)
			if !c.late {
				b.do(b.save("log.txt", c.next))
			}
			close(gate)
			b.flush()
			if c.late {
				b.do(b.save("log.txt", c.next))
				b.flush()
			}
			want := map[string]string{"log.txt": c.want}
			equal(t, "server", server(t, m), want)
			equal(t, "mount", b.tree(), want)
		})
	}
}
