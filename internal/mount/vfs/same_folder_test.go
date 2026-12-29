package vfs

import (
	"maps"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

// A new folder is sent again after no answer came, and was renamed here
// meanwhile. If someone else made a folder there, theirs is not renamed.
func TestSameFolderAfterReconnect(t *testing.T) {
	t.Parallel()
	type tree = map[string]string
	for _, tc := range []struct {
		name         string
		fault        int32
		forget       bool
		other, again string // how the other folder came there, and what else is done here
		want         tree
	}{
		{name: "reply lost", fault: loseReply, want: tree{"mine/": "", "mine/f": "ours"}},
		{name: "not sent, nobody else", fault: loseSend, want: tree{"mine/": "", "mine/f": "ours"}},
		{name: "not sent, someone else", fault: loseSend, other: "made", want: tree{"box/": "", "box/f": "theirs", "mine/": "", "mine/f": "ours"}},
		{name: "not sent, someone else moved one there", fault: loseSend, other: "moved", want: tree{"box/": "", "box/f": "theirs", "mine/": "", "mine/f": "ours"}},
		{name: "not sent, someone else, new folder here", fault: loseSend, other: "made", again: "g", want: tree{"box/": "", "box/f": "theirs", "box/g": "new", "mine/": "", "mine/f": "ours"}},
		// Nothing tells that the folder is ours. It stays, empty.
		{name: "reply lost, key forgotten", fault: loseReply, forget: true, want: tree{"box/": "", "mine/": "", "mine/f": "ours"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := apitest.NewMem("team")
			a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
			if tc.other == "moved" {
				b.do(b.mkdir("old"))
				b.do(b.save("old/f", "theirs"))
				b.flush()
				a.waitRead("old/f", "theirs")
			}
			a.do(a.fs.Close())
			line := &unsure{Drive: a.drive.Drive, cut: func() { a.drive.down.Store(true) }}
			a.drive.Drive = line
			a.open()
			line.fault.Store(tc.fault)
			a.do(a.mkdir("box"))
			a.waitFor("the folder to go out", a.drive.down.Load)
			switch tc.other {
			case "made":
				b.do(b.mkdir("box"))
				b.do(b.save("box/f", "theirs"))
			case "moved":
				b.do(b.move("old", "box"))
			}
			b.flush()
			d := m.Open(apitest.Grant{Actor: actor("reader")})
			folder, _ := d.Stat(bg, "box")
			file, _ := d.Stat(bg, "box/f")

			a.do(a.save("box/f", "ours"))
			a.do(a.move("box", "mine"))
			if tc.again != "" {
				a.do(a.mkdir("box"))
				a.do(a.save("box/"+tc.again, "new"))
			}
			line.forget.Store(tc.forget)
			a.drive.partition(false)
			a.waitFor("an answer to the folder", func() bool { return line.first.Load() != nil })
			a.flush()

			equal(t, "server", server(t, m), tc.want)
			a.waitFor("the news", func() bool { return maps.Equal(a.tree(), tc.want) })
			equal(t, "mount", a.tree(), tc.want)
			at := "mine"
			if tc.other != "" {
				at = "box"
				if e, err := d.Stat(bg, "box/f"); err != nil || e.ID != file.ID || e.Rev != file.Rev {
					t.Errorf("their file was %+v, now %+v, %v", file, e, err)
				}
			}
			if folder.ID != "" && !tc.forget {
				if e, err := d.Stat(bg, at); err != nil || e.ID != folder.ID || tc.other != "" && e.Rev != folder.Rev {
					t.Errorf("the folder that was there was %+v, now %+v, %v", folder, e, err)
				}
			}
		})
	}
}
