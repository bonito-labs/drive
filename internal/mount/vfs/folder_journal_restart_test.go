package vfs

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// Interrupt recovery after the answer lookup but before the first feed read.
type pausedFolderFeed struct {
	api.Drive
	stopped atomic.Bool
}

func (d *pausedFolderFeed) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	d.stopped.Store(true)
	<-ctx.Done()
	return api.ChangePage{}, ctx.Err()
}

func TestSecondRestartAfterFolderLookup(t *testing.T) {
	for _, lost := range []string{"request", "reply"} {
		t.Run(lost, func(t *testing.T) {
			agent, owner := splitDrives(t)
			line := &lossy{Drive: agent, takes: lost == "reply", lookupOnly: true}
			line.lose.Store(100)
			s := &splitRig{owner: owner, rig: &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{Drive: line}}}
			s.open()
			t.Cleanup(func() {
				if s.fs != nil {
					s.fs.Close()
				}
			})
			func() {
				s.fs.order.Lock()
				defer s.fs.order.Unlock()
				s.atOnce(s.mkdir("box"), s.mkdir("box/empty"), s.mkdir("spare"), s.save("box/a", "A"), s.save("box/b", "A"))
			}()
			s.waitFor("folder batch", func() bool { return line.asked.Load() != nil })
			s.crash()
			if n := len(line.asked.Load().Ops); n != 5 {
				t.Fatalf("first batch had %d operations", n)
			}
			before := line.keys.Load()
			line.lose.Store(0)
			feed := &pausedFolderFeed{Drive: line}
			s.rig.drive.Drive = feed
			s.open()
			s.waitFor("first feed after lookup", feed.stopped.Load)
			s.crash()
			lookups := line.keys.Load()
			if lookups <= before || line.replayed.Load() {
				t.Fatal("expected an answer lookup without replaying the request")
			}

			s.rig.drive.Drive = line
			s.open()
			s.waitFor("automatic recovery", func() bool { return s.fs.current.Load() && s.fs.Status().Unsent == 0 })
			want := map[string]string{"box/": "", "box/empty/": "", "spare/": "", "box/a": "A", "box/b": "A"}
			equal(t, "local", s.tree(), want)
			equal(t, "drive", s.drive(), want)
			info, err := owner.Info(bg)
			s.do(err)
			if info.Seq != 1 || line.keys.Load() != lookups {
				t.Fatalf("got sequence %d and %d new lookups, want one commit and no repeat lookup", info.Seq, line.keys.Load()-lookups)
			}
		})
	}
}
