package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

// A viewer may still have the moved file open while an editor starts
// working on the replacement. Compare that with saving a stale buffer
// before any program here has read the replacement.
func TestReadReplacementWithOriginalOpen(t *testing.T) {
	const old, moved = "order.txt", "print-order.txt"
	for _, scenario := range []string{"unread", "read replacement", "read then close viewer"} {
		for _, mode := range []string{"atomic", "in-place"} {
			t.Run(scenario+"/"+mode, func(t *testing.T) {
				m := apitest.NewMem("team")
				a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
				a.do(a.save(old, "400 matte"))
				a.flush()
				b.waitRead(old, "400 matte")
				first, err := b.walk(old)
				b.do(err)
				b.do(b.fs.Open(bg, first, false))
				a.do(a.move(old, moved))
				a.flush()
				b.waitRead(moved, "400 matte")
				a.do(a.save(old, "75 gloss"))
				a.flush()
				created, err := a.drive.Stat(bg, old)
				a.do(err)
				b.waitFor("replacement", func() bool { return b.fs.Seq() >= created.Rev })
				second, err := b.walk(old)
				b.do(err)
				if first == second {
					t.Fatal("expected a new entry")
				}
				text := "400 foil"
				if scenario != "unread" {
					b.do(b.fs.Open(bg, second, false))
					defer b.fs.Release(bg, second, false)
					b.waitRead(old, "75 gloss")
					text = "90 gloss"
				}
				if scenario == "read then close viewer" {
					b.fs.Release(bg, first, false)
				} else {
					defer b.fs.Release(bg, first, false)
				}
				if mode == "atomic" {
					b.do(b.save(".edit.tmp", text))
					b.do(b.move(".edit.tmp", old))
				} else {
					b.do(b.save(old, text))
				}
				b.flush()
				current, err := b.drive.Stat(bg, old)
				b.do(err)
				if current.ID != created.ID {
					t.Fatal("saving at the old name replaced the new entry")
				}
				want := map[string]string{old: text, moved: "400 matte"}
				conflicts := b.fs.Status().Conflicts
				if scenario == "unread" {
					if len(conflicts) != 1 || current.Rev != created.Rev {
						t.Fatalf("saving without reading changed the replacement or lost the copy: %v", server(t, m))
					}
					kept, err := b.drive.Stat(bg, conflicts[0])
					b.do(err)
					if kept.CopyOf != created.ID {
						t.Fatalf("wrong copy: %+v", kept)
					}
					want[old], want[conflicts[0]] = "75 gloss", text
				} else if len(conflicts) != 0 || current.Rev <= created.Rev {
					t.Fatalf("editing the replacement made a copy or did not advance it: %v", server(t, m))
				}
				equal(t, "server", server(t, m), want)
			})
		}
	}
}
