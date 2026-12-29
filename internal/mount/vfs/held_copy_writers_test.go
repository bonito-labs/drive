package vfs

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
)

// Hold the answer until a second program opens the copy delivered by the feed.
type copyAnswer struct {
	api.Drive
	seen, resume chan struct{}
}

func (l *copyAnswer) Commit(ctx context.Context, q api.CommitRequest) (api.CommitResult, error) {
	if q.AnswerFor != nil && q.WithdrawIf == nil {
		select {
		case l.seen <- struct{}{}:
		default:
		}
		select {
		case <-l.resume:
		case <-ctx.Done():
			return api.CommitResult{}, ctx.Err()
		}
	}
	return l.Drive.Commit(ctx, q)
}

func TestHeldCopyTwoWriters(t *testing.T) {
	const path = "report.bin"
	for _, tc := range []struct {
		name                                string
		first, second, early, offline, exec bool
	}{
		{name: "unchanged"},
		{name: "exec only", exec: true},
		{name: "original", first: true},
		{name: "copy", second: true},
		{name: "both", first: true, second: true},
		{name: "offline", first: true, second: true, offline: true},
		{name: "copy before answer", first: true, second: true, early: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newSplitRig(t)
				commit := func(op api.Op) api.Entry {
					r, err := s.owner.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
					s.do(err)
					return r.Results[0].Entry
				}
				create := func(text string) api.Entry {
					return commit(api.Op{Kind: api.OpPut, Path: path, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}})
				}
				seed := create("SEED")
				_, err := s.owner.SetRules(bg, api.Rules{Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActCreate}, Effect: api.RuleHold}}})
				s.do(err)
				s.waitRead(path, "SEED")
				s.rig.drive.partition(true)
				s.waitFor("offline", func() bool { return !s.fs.current.Load() })
				s.do(s.save(path, "EDIT"))
				s.do(s.fs.Close())
				commit(api.Op{Kind: api.OpDelete, ID: seed.ID, Base: seed.Rev})
				peer := create("PEER")
				l := &copyAnswer{Drive: s.agent, seen: make(chan struct{}, 1), resume: make(chan struct{})}
				s.wire.Drive = l
				s.rig.drive.partition(false)
				s.open()
				s.waitFor("held copy", func() bool { return s.held(path) != "" })
				cp := s.asked()
				a, err := s.walk(path)
				s.do(err)
				s.do(s.fs.Open(bg, a, true))
				_, err = apitest.Settle(bg, s.owner, s.held(path), true)
				s.do(err)
				select {
				case <-l.seen:
				case <-time.After(6 * time.Second):
					t.Fatal("no answer lookup")
				}
				c, err := s.owner.Stat(bg, cp)
				s.do(err)
				b, err := s.walk(cp)
				s.do(err)
				s.do(s.fs.Open(bg, b, true))
				read := func(ino fsys.Ino, want string) {
					t.Helper()
					got, err := s.readIno(ino)
					s.do(err)
					s.check("open handle", got, want)
				}
				read(a, "EDIT")
				read(b, "EDIT")
				if tc.early {
					s.do(s.fs.Write(bg, b, []byte("NEXT"), 0))
				}
				close(l.resume)
				synctest.Wait()
				want := map[string]string{path: "PEER", cp: "EDIT"}
				if tc.early {
					want[cp] = "NEXT"
				}
				equal(t, "after answer", s.tree(), want)
				read(a, "EDIT")
				read(b, want[cp])
				if tc.offline {
					s.rig.drive.partition(true)
					s.waitFor("offline again", func() bool { return !s.fs.current.Load() })
				}
				if tc.second && !tc.early {
					s.do(s.fs.Write(bg, b, []byte("NEXT"), 0))
					want[cp] = "NEXT"
				}
				read(a, "EDIT")
				var extra string
				if tc.first || tc.exec {
					first := "EDIT"
					if tc.exec {
						mode := uint32(0o755)
						_, err := s.fs.Setattr(bg, a, fsys.SetAttr{Mode: &mode})
						s.do(err)
					} else {
						first = "MINE"
						s.do(s.fs.Write(bg, a, []byte(first), 0))
					}
					read(a, first)
					extra, _, _ = s.fs.Path(a)
					if extra == "" || extra == path || extra == cp {
						t.Fatalf("no independent path for first writer: %q", extra)
					}
					want[extra] = first
				}
				read(b, want[cp])
				s.do(s.fs.Sync(bg, b))
				s.do(s.fs.Sync(bg, a))
				s.fs.Release(bg, b, true)
				s.fs.Release(bg, a, true)
				if tc.offline {
					s.crash()
					s.open()
					equal(t, "offline restart", s.tree(), want)
					if left := s.fs.Status().Unsent; left != 2 {
						t.Fatalf("unsent %d", left)
					}
					s.rig.drive.partition(false)
					s.waitFor("online", s.fs.current.Load)
				}
				if extra != "" {
					id := s.one(extra)
					equal(t, "waiting for new create", s.tree(), want)
					s.approve(id)
				}
				s.flush()
				s.reopen()
				s.flush()
				equal(t, "after restart", s.tree(), want)
				equal(t, "drive", s.drive(), want)
				for p := range want {
					e, err := s.owner.Stat(bg, p)
					s.do(err)
					ino, err := s.walk(p)
					s.do(err)
					s.fs.mu.Lock()
					n := s.fs.nodes[ino]
					bound := n != nil && n == s.fs.byID[e.ID] && n.ID == e.ID && n.RRev == e.Rev && n.RCID == e.CID
					s.fs.mu.Unlock()
					if !bound || e.ID == seed.ID {
						t.Fatalf("bad mapping for %s", p)
					}
					switch p {
					case path:
						if e.ID != peer.ID || e.Rev != peer.Rev || e.CID != peer.CID {
							t.Fatal("changed peer")
						}
					case cp:
						if e.ID != c.ID || e.CopyOf != peer.ID || e.ID == peer.ID {
							t.Fatal("changed copy identity")
						}
					case extra:
						if e.Exec != tc.exec || e.ID == c.ID || e.ID == peer.ID {
							t.Fatal("wrong mode or identity for new edit")
						}
					}
				}
			})
		})
	}
}
