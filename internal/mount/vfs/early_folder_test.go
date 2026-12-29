package vfs

import (
	"context"
	"errors"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// Pause the first held reply after the drive has recorded the request.
type folderReply struct {
	api.Drive
	wait chan struct{}
	lose bool
}

func (d *folderReply) Commit(ctx context.Context, q api.CommitRequest) (api.CommitResult, error) {
	r, err := d.Drive.Commit(ctx, q)
	if d.wait != nil && api.CodeOf(err) == api.CodeHeld {
		wait := d.wait
		d.wait = nil
		select {
		case <-ctx.Done():
			return api.CommitResult{}, ctx.Err()
		case <-wait:
		}
		if d.lose {
			return api.CommitResult{}, errDown
		}
	}
	return r, err
}

// A person can refuse a whole folder before the mount sees even the hold.
// Replanning the batch must not ask again about the unchanged files.
func TestEarlyFolderRefusal(t *testing.T) {
	for _, backend := range []string{"memory", "http"} {
		for _, when := range []string{"before reply", "lost reply", "closed", "edited before reply"} {
			t.Run(backend+"/"+when, func(t *testing.T) {
				t.Parallel()
				owner, agent, peer := heldEditDrive(t, backend)
				wait := make(chan struct{})
				line := &folderReply{Drive: agent, wait: wait, lose: when == "lost reply"}
				s := &splitRig{agent: agent, owner: owner, wire: &splitWire{Drive: line}}
				s.rig = &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: s.wire}}
				_, err := owner.SetRules(bg, api.Rules{Rules: []api.Rule{{
					ID: "own", What: []api.Act{api.ActCreate}, Where: []string{"box/*.txt"}, Effect: api.RuleHold,
				}}})
				s.do(err)
				open := func() {
					s.fs, err = Open(bg, Options{Drive: s.rig.drive, Dir: s.dir, Session: "first", Own: func(a api.Actor) bool {
						return a.User == actor("ada").User && a.Label == actor("ada").Label
					}})
					s.do(err)
				}
				open()
				t.Cleanup(func() {
					if s.fs != nil {
						s.fs.Close()
					}
				})
				func() {
					s.fs.order.Lock()
					defer s.fs.order.Unlock()
					s.atOnce(s.mkdir("box"), s.save("box/a.txt", "A"), s.save("box/b.txt", "B"), s.save("other", "C"))
				}()
				var id string
				s.waitFor("folder request", func() bool {
					id = s.holds()["box/a.txt+box/b.txt"]
					return id != ""
				})
				s.wire.mu.Lock()
				batch := s.wire.saves[0]
				s.wire.mu.Unlock()
				if len(batch.Ops) != 4 || batch.Ops[0].Kind != api.OpMkdir {
					t.Fatalf("first request: %s", s.commits())
				}
				alias := api.CommitRequest{Key: api.NewKey(), Session: "peer", Ops: batch.Ops}
				var held *api.Error
				if _, err := peer.Commit(bg, alias); !errors.As(err, &held) || held.Code != api.CodeHeld || held.Hold != id {
					t.Fatalf("peer did not share the folder request: %v", err)
				}
				if when == "closed" {
					s.do(s.fs.Close())
				}
				s.refuse(id)
				edited := when == "edited before reply"
				if edited {
					s.do(s.save("box/a.txt", "new"))
				}
				close(wait)
				if when == "closed" {
					open()
				}
				want := map[string]string{"box/": "", "box/a.txt": "A", "box/b.txt": "B", "other": "C"}
				if !edited {
					for range 2 {
						s.settle()
						equal(t, "local", s.tree(), want)
						if got := s.asked(); got != "" || s.files() != "other" || s.requests() != 2 {
							t.Fatalf("after refusal, holds %q, drive %q, sent %q", got, s.files(), s.wire.sent())
						}
						s.do(s.fs.Close())
						open()
					}
					s.do(s.save("box/a.txt", "new"))
				}
				s.settle()
				for _, q := range []api.CommitRequest{batch, alias} {
					hash, err := q.RequestHash()
					s.do(err)
					_, err = agent.Commit(bg, api.CommitRequest{Key: q.Key, AnswerFor: hash[:]})
					if !errors.As(err, &held) || held.Code != api.CodeForbidden || held.Withdrawn != "" {
						t.Fatalf("lost the refusal for %q: %v", q.Session, err)
					}
				}
				s.check("only the new save asks", s.asked(), "box/a.txt")
				equal(t, "before approval", s.drive(), map[string]string{"box/": "", "other": "C"})
				s.approve(s.holds()["box/a.txt"])
				if left := s.settle(); left != 1 || s.held("box/b.txt") != saidNo {
					t.Fatalf("only the unchanged sibling should remain refused: %+v", s.fs.Status())
				}
				want["box/a.txt"] = "new"
				equal(t, "local", s.tree(), want)
				equal(t, "drive", s.drive(), map[string]string{"box/": "", "box/a.txt": "new", "other": "C"})
				s.check("after approval", s.asked(), "")
			})
		}
	}
}
