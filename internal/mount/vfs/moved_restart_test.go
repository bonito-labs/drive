package vfs

import (
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestRestartAfterMoveOfUnsentSave(t *testing.T) {
	for _, tc := range []struct {
		name         string
		read, rename bool
	}{
		{"truncate", false, false}, {"rename", false, true}, {"read before restart", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := apitest.NewMem("team")
			a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
			a.do(a.save("draft.txt", "start\n"))
			a.flush()
			b.waitRead("draft.txt", "start\n")
			b.drive.partition(true)
			b.do(b.save("draft.txt", "unsent\n"))
			a.do(a.move("draft.txt", "log.txt"))
			a.flush()
			// Deliver the move while uploads are still blocked.
			page, err := a.drive.Changes(bg, b.fs.Seq(), 100)
			b.do(err)
			b.do(b.fs.apply(bg, page))
			if tc.read {
				b.waitRead("log.txt", "unsent\n")
			}
			b.do(b.fs.journal.flush(false))
			b.crash()
			b.open()
			if tc.rename {
				b.do(b.save(".log.tmp", "replacement\n"))
				b.do(b.move(".log.tmp", "log.txt"))
			} else {
				b.do(b.save("log.txt", "replacement\n"))
			}
			b.crash()
			b.open()
			b.drive.partition(false)
			b.flush()
			got := server(t, m)
			if tc.read {
				equal(t, "server", got, map[string]string{"log.txt": "replacement\n"})
			} else {
				if len(got) != 2 || got["log.txt"] != "unsent\n" {
					t.Fatalf("server: %q", got)
				}
				for p, body := range got {
					if p != "log.txt" && body != "replacement\n" {
						t.Fatalf("server: %q", got)
					}
				}
			}
			equal(t, "mount", b.tree(), got)
		})
	}
}
