package vfs

import (
	"context"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type lateFolder struct {
	api.Drive
	reply     chan struct{}
	afterRead func()
}

func (d *lateFolder) Commit(ctx context.Context, q api.CommitRequest) (api.CommitResult, error) {
	r, err := d.Drive.Commit(ctx, q)
	select {
	case <-ctx.Done():
		return api.CommitResult{}, ctx.Err()
	case <-d.reply:
		return r, err
	}
}

func (d *lateFolder) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	m, err := d.Drive.Manifest(ctx, id, rev)
	if err == nil && rev == 0 && d.afterRead != nil {
		d.afterRead()
		d.afterRead = nil
	}
	return m, err
}

// A late reply names the original file, even when a peer has since moved it.
// The peer can also move it between the manifest check and our guarded move.
func TestFolderChildSource(t *testing.T) {
	for _, action := range []string{"unlink", "rename", "after check", "rename then unlink offline"} {
		t.Run(action, func(t *testing.T) {
			agent, owner := splitDrives(t)
			line := &lateFolder{Drive: agent, reply: make(chan struct{})}
			s := &splitRig{agent: agent, owner: owner}
			s.rig = &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: line}}
			s.open()
			t.Cleanup(func() {
				if s.fs != nil {
					s.fs.Close()
				}
			})
			const src = "box/a.txt"
			func() {
				s.fs.order.Lock()
				defer s.fs.order.Unlock()
				s.atOnce(s.mkdir("box"), s.save(src, "A"), s.save("box/b.txt", "B"))
			}()
			s.waitFor("original save", func() bool { _, err := owner.Stat(bg, src); return err == nil })
			old, err := owner.Stat(bg, src)
			s.do(err)
			movePeer := func() {
				_, err := owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMove, ID: old.ID, Base: old.Rev, To: "peer.txt"}}})
				if err != nil {
					t.Errorf("peer move: %v", err)
				}
			}
			want := map[string]string{"box/": "", "box/b.txt": "B"}
			if action == "rename then unlink offline" {
				s.rig.drive.partition(true)
				s.crash()
				s.open()
				s.do(s.move(src, "outside.txt"))
				s.do(s.remove("outside.txt"))
				s.crash()
				close(line.reply)
				s.rig.drive.partition(false)
				s.open()
			} else {
				if action == "unlink" {
					s.do(s.remove(src))
				} else {
					s.do(s.move(src, "outside.txt"))
					want["outside.txt"] = "A"
				}
				if action == "after check" {
					line.afterRead = movePeer
				} else {
					movePeer()
				}
				want["peer.txt"] = "A"
				close(line.reply)
			}
			s.flush()
			equal(t, "drive", s.drive(), want)
			if want["peer.txt"] != "" {
				e, err := owner.Stat(bg, "peer.txt")
				if err != nil || e.ID != old.ID || e.Rev != old.Rev+1 {
					t.Fatalf("changed peer entry: %+v %v", e, err)
				}
			}
			s.waitFor("feed", func() bool { return len(s.tree()) == len(want) })
			equal(t, "mount", s.tree(), want)
		})
	}
}
