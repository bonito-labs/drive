package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestRestartAfterMergedSave(t *testing.T) {
	const (
		start  = "2026-12-26 10:00:00 start\n"
		ada    = "2026-12-26 10:00:01 ada built it\n"
		bob    = "2026-12-26 10:00:02 bob tried it\n"
		later  = "2026-12-26 10:00:03 bob shipped it\n"
		orig   = "1\n2\n3\n4\n5\n"
		mine   = "bob\n2\n3\n4\n5\n"
		theirs = "1\n2\n3\n4\nada\n"
		both   = "bob\n2\n3\n4\nada\n"
	)
	for _, tc := range []struct {
		name, initial, local, remote, merged, next, want string
		read                                             bool
	}{
		{"undo", orig, mine, theirs, both, orig, theirs, false},
		{"append", start, start + bob, start + ada, start + ada + bob, start + bob + later, start + ada + bob + later, false},
		{"read merged text", orig, mine, theirs, both, orig, orig, true},
	} {
		for _, method := range []string{"truncate", "rename"} {
			for _, pending := range []bool{false, true} {
				name := tc.name + " " + method
				if pending {
					name += " pending"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					m := apitest.NewMem("team")
					a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
					a.do(a.save("log.txt", tc.initial))
					a.flush()
					b.waitRead("log.txt", tc.initial)
					b.drive.partition(true)
					b.do(b.save("log.txt", tc.local))
					a.do(a.save("log.txt", tc.remote))
					a.flush()
					b.drive.partition(false)
					b.flush()
					equal(t, "merged", server(t, m), map[string]string{"log.txt": tc.merged})
					if tc.read {
						b.waitRead("log.txt", tc.merged)
					}
					b.do(b.fs.journal.flush(false))
					b.drive.partition(true)
					save := func() {
						if method == "rename" {
							b.do(b.save(".log.tmp", tc.next))
							b.do(b.move(".log.tmp", "log.txt"))
						} else {
							b.do(b.save("log.txt", tc.next))
						}
					}
					if pending {
						save()
					}
					b.crash()
					b.open()
					if !pending {
						save()
					}
					b.drive.partition(false)
					b.flush()
					equal(t, "server", server(t, m), map[string]string{"log.txt": tc.want})
				})
			}
		}
	}
}

// A's pending save merges with a remote edit while B writes to the same file.
// The two local saves get separate revisions, so each has its own session.
func TestSaveDuringRecoveredMerge(t *testing.T) {
	m := apitest.NewMem("team")
	b := newRig(t, m, "bob")
	b.do(b.save("log.txt", "1\n2\n3\n4\n5\n"))
	b.flush()
	a := &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{Drive: m.Open(apitest.Grant{Actor: actor("ada")})}}
	open := func(session string) {
		t.Helper()
		var err error
		a.fs, err = Open(bg, Options{Drive: a.drive, Dir: a.dir, Session: session})
		a.do(err)
	}
	open("A")
	t.Cleanup(func() {
		if a.fs != nil {
			a.fs.Close()
		}
	})
	a.waitRead("log.txt", "1\n2\n3\n4\n5\n")
	a.drive.partition(true)
	a.do(a.save("log.txt", "A\n2\n3\n4\n5\n"))
	a.crash()
	b.do(b.save("log.txt", "1\n2\n3\n4\nremote\n"))
	b.flush()

	gate := make(chan struct{})
	a.drive.hold = gate
	a.drive.partition(false)
	open("B")
	a.waitFor("recovered commit", func() bool { return a.drive.held.Load() > 0 })
	a.do(a.save("log.txt", "A\n2\nB\n4\n5\n"))
	close(gate)
	a.flush()
	equal(t, "server", server(t, m), map[string]string{"log.txt": "A\n2\nB\n4\nremote\n"})
	h := history(t, m, "log.txt")
	if len(h) != 4 {
		t.Fatalf("got %d revisions, want 4", len(h))
	}
	if first, next := h[2].Entry.Actor.Session, h[3].Entry.Actor.Session; first != "A" || next != "B" {
		t.Fatalf("merged save and following edit have sessions %q and %q, want A and B", first, next)
	}
}
