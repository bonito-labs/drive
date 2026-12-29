package vfs

import (
	"context"
	"maps"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// deaf is a drive that answers no commit. It may still take them.
type deaf struct {
	api.Drive
	on, takes bool
	asked     atomic.Pointer[api.CommitRequest]
}

func (d *deaf) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if !d.on {
		return d.Drive.Commit(ctx, req)
	}
	if d.takes {
		if _, err := d.Drive.Commit(ctx, req); err != nil {
			return api.CommitResult{}, err
		}
	}
	d.asked.Store(&req)
	return api.CommitResult{}, errDown
}

// A new file was sent and no answer came. When the entry shows up, its place and
// content do not say who made it. The next save belongs to it only if it is the
// one from here.
func TestLostAnswerOrSomeoneElse(t *testing.T) {
	t.Parallel()
	ada, bob := actor("ada"), actor("bob")
	other := ada
	other.Label = "ada's desktop"
	for _, c := range []struct {
		name    string
		arrived bool
		session string // of the first save
		by      api.Actor
		as      string // the session of the other writer
		same    bool   // it also has the time of the first save
	}{
		{name: "arrived", arrived: true},
		{name: "arrived in a session", arrived: true, session: "one"},
		{name: "another person", by: bob},
		{name: "another person, all else equal", session: "one", by: bob, as: "one", same: true},
		{name: "another computer, all else equal", session: "one", by: other, as: "one", same: true},
		{name: "another session, all else equal", session: "one", by: ada, as: "two", same: true},
		{name: "no session there", session: "one", by: ada, same: true},
		{name: "no session here", by: ada, as: "two", same: true},
		{name: "another save of the session", session: "one", by: ada, as: "one"},
		{name: "another save without a session", by: ada},
	} {
		for _, replaced := range []bool{false, true} {
			name := c.name
			if replaced {
				name += ", replaced"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				m := apitest.NewMem("team")
				line := &deaf{Drive: m.Open(apitest.Grant{Actor: ada}), on: true, takes: c.arrived}
				r := &rig{t: t, name: "ada", dir: filepath.Join(t.TempDir(), "ada"), drive: &flaky{name: "ada", Drive: line}}
				open := func(session string) {
					t.Helper()
					var err error
					r.fs, err = Open(bg, Options{Drive: r.drive, Dir: r.dir, Session: session, Own: func(by api.Actor) bool {
						return by.User == ada.User && by.Label == ada.Label && by.Kind == ada.Kind
					}})
					r.do(err)
				}
				open(c.session)
				t.Cleanup(func() { r.fs.Close() })
				r.do(r.save("new.txt", "first\n"))
				r.waitFor("the first save to go out", func() bool { return line.asked.Load() != nil })
				r.crash()
				line.on = false

				all := m.Open(apitest.Grant{Actor: c.by})
				if !c.arrived {
					op := api.Op{Kind: api.OpPut, Path: "new.txt", Content: &api.Content{Size: 6, Inline: []byte("first\n")}}
					if c.same {
						op.ModTime = line.asked.Load().Ops[0].ModTime
					}
					_, err := all.Commit(bg, api.CommitRequest{Key: api.NewKey(), Session: c.as, Ops: []api.Op{op}})
					r.do(err)
				}
				made, err := all.Stat(bg, "new.txt")
				r.do(err)

				r.drive.down.Store(true)
				open("the next run")
				time.Sleep(2 * time.Millisecond)
				if replaced {
					r.do(r.save("new.txt.tmp", "first\nsecond\n"))
					r.do(r.move("new.txt.tmp", "new.txt"))
				} else {
					r.do(r.save("new.txt", "first\nsecond\n"))
				}
				r.drive.partition(false)
				r.flush()

				got := server(t, m)
				want := map[string]string{"new.txt": "first\nsecond\n"}
				if !c.arrived {
					want["new.txt"] = "first\n"
					for p := range got {
						if strings.HasPrefix(p, "new (conflict") {
							want[p] = "first\nsecond\n"
						}
					}
					if len(want) != 2 {
						t.Error("the next save went into a file that someone else made")
					}
				}
				equal(t, "server", got, want)
				if tree := r.tree(); !maps.Equal(tree, want) {
					t.Errorf("mount: %q, want %q", tree, want)
				}
				if e, err := all.Stat(bg, "new.txt"); err != nil || e.ID != made.ID || !c.arrived && e.Rev != made.Rev {
					t.Errorf("new.txt is %s at %d, want %s at %d: %v", e.ID, e.Rev, made.ID, made.Rev, err)
				}
			})
		}
	}
}
