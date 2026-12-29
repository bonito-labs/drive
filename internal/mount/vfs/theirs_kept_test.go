package vfs

import (
	"maps"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// A new entry is sent again after no answer came. What others made under its
// name meanwhile keeps its spelling and its folder.
func TestTheirsKeptAfterReconnect(t *testing.T) {
	t.Parallel()
	type tree = map[string]string
	type act = func(r *rig) error
	mk := func(p string) act { return func(r *rig) error { return r.mkdir(p) } }
	sv := func(p, text string) act { return func(r *rig) error { return r.save(p, text) } }
	mv := func(a, b string) act { return func(r *rig) error { return r.move(a, b) } }
	for _, tc := range []struct {
		name         string
		shared       bool // the folder box is there and both know it
		make, then   act  // what goes out without an answer, and what is done here before the retry
		fault        int32
		others       []act
		theirs, ours string // a path that others made, and one that shows where ours went
		want         tree
	}{
		{name: "file, case", make: sv("new.txt", "x"), then: mv("new.txt", "New.txt"), fault: loseSend,
			others: []act{sv("new.txt", "x")}, theirs: "new.txt", want: tree{"new.txt": "x"}},
		{name: "file, case, reply lost", make: sv("new.txt", "x"), then: mv("new.txt", "New.txt"), fault: loseReply,
			want: tree{"New.txt": "x"}},
		{name: "folder, case", make: mk("box"), then: mv("box", "Box"), fault: loseSend,
			others: []act{mk("box"), sv("box/f", "theirs")}, theirs: "box", want: tree{"box/": "", "box/f": "theirs"}},
		{name: "folder, case, reply lost", make: mk("box"), then: mv("box", "Box"), fault: loseReply,
			want: tree{"Box/": ""}},
		{name: "folder, their spelling", make: mk("box"), fault: loseSend,
			others: []act{mk("Box"), sv("Box/f", "theirs")}, theirs: "Box", want: tree{"Box/": "", "Box/f": "theirs"}},
		{name: "they moved the parent, file", shared: true, make: sv("box/new", "x"), fault: loseSend,
			others: []act{mv("box", "old"), mk("box"), sv("box/new", "x")}, theirs: "box/new",
			want: tree{"box/": "", "box/new": "x", "old/": "", "old/keep": "k", "old/new": "x"}},
		{name: "they moved the parent, folder", shared: true, make: mk("box/sub"), fault: loseSend,
			others: []act{mv("box", "old"), mk("box"), mk("box/sub"), sv("box/sub/f", "theirs")}, theirs: "box/sub",
			want: tree{"box/": "", "box/sub/": "", "box/sub/f": "theirs", "old/": "", "old/keep": "k", "old/sub/": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := apitest.NewMem("team")
			a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
			if tc.shared {
				b.do(b.mkdir("box"))
				b.do(b.save("box/keep", "k"))
				b.flush()
				a.waitRead("box/keep", "k")
			}
			a.do(a.fs.Close())
			line := &unsure{Drive: a.drive.Drive, cut: func() { a.drive.down.Store(true) }}
			a.drive.Drive = line
			a.open()
			var sent atomic.Int32
			a.drive.ops = func(api.CommitRequest) { sent.Add(1) }
			line.fault.Store(tc.fault)
			a.do(tc.make(a))
			a.waitFor("the change to go out", a.drive.down.Load)
			for _, do := range tc.others {
				b.do(do(b))
				b.flush()
			}
			d := m.Open(apitest.Grant{Actor: actor("reader")})
			var was api.Entry
			if tc.theirs != "" {
				var err error
				was, err = d.Stat(bg, tc.theirs)
				a.do(err)
			}
			if tc.then != nil {
				a.do(tc.then(a))
			}
			a.drive.partition(false)
			a.waitFor("the retry", func() bool { return sent.Load() > 1 })
			a.flush()
			// Seq counts our own commit too, so it does not tell that all news is in.
			a.waitFor("the news", func() bool { return maps.Equal(a.tree(), tc.want) })
			a.flush()

			equal(t, "server", server(t, m), tc.want)
			equal(t, "mount", a.tree(), tc.want)
			if tc.theirs != "" {
				is, err := d.Stat(bg, tc.theirs)
				if err != nil || is.ID != was.ID || is.Name != was.Name || is.Parent != was.Parent || is.Rev != was.Rev || is.CID != was.CID {
					t.Errorf("their entry was %+v, now %+v, %v", was, is, err)
				}
			}
		})
	}
}
