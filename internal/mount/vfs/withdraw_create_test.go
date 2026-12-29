package vfs

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

type delayedCreate struct {
	api.Drive
	owner                   api.Drive
	mode                    string
	first                   atomic.Pointer[api.CommitRequest]
	release                 chan struct{}
	lookups, attempts, puts atomic.Int32
	bad, offline            atomic.Bool
}

func (d *delayedCreate) Commit(ctx context.Context, q api.CommitRequest) (api.CommitResult, error) {
	if q.AnswerFor == nil {
		res, err := d.Drive.Commit(ctx, q)
		if d.puts.Add(1) == 1 {
			d.first.Store(&q)
			select {
			case <-ctx.Done():
				return api.CommitResult{}, ctx.Err()
			case <-d.release:
			}
			if d.mode == "retry" || d.mode == "not found" {
				return api.CommitResult{}, errDown
			}
		}
		return res, err
	}
	first := d.first.Load()
	hash, err := first.RequestHash()
	if err != nil || !bytes.Equal(q.AnswerFor, hash[:]) || q.Key != first.Key || len(q.Ops) != 0 {
		d.bad.Store(true)
	}
	if d.offline.Load() {
		return api.CommitResult{}, errDown
	}
	if q.WithdrawIf == nil {
		if d.lookups.Add(1) == 1 && d.mode == "not found" {
			return api.CommitResult{}, api.Errorf(api.CodeNotFound, "No answer yet.")
		}
		return d.Drive.Commit(ctx, q)
	}
	if d.lookups.Load() == 0 || !slices.Equal(q.WithdrawIf.Obsolete, []int{1}) {
		d.bad.Store(true)
	}
	if d.mode == "approve" || d.mode == "refuse" {
		if _, err := apitest.Settle(ctx, d.owner, q.WithdrawIf.Hold, d.mode == "approve"); err != nil {
			d.bad.Store(true)
		}
	}
	res, err := d.Drive.Commit(ctx, q)
	if d.mode == "missing" {
		d.offline.Store(true)
		err = errDown
	}
	d.attempts.Add(1)
	return res, err
}

func TestWithdrawDeletedCreate(t *testing.T) {
	for _, mode := range []string{"late", "retry", "not found", "heard", "reopen", "missing", "approve", "refuse", "shared", "replace", "edit"} {
		t.Run(mode, func(t *testing.T) {
			m := apitest.NewMem("team")
			who := actor("ada")
			who.Kind = api.AgentToken
			agent := m.Open(apitest.Grant{Actor: who})
			owner := m.Open(apitest.Grant{Actor: actor("olga"), Owner: true})
			d := &delayedCreate{Drive: agent, owner: owner, mode: mode, release: make(chan struct{})}
			r := &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: d}}
			_, err := owner.SetRules(bg, api.Rules{Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActCreate}, Effect: api.RuleHold}}})
			r.do(err)
			r.open()
			t.Cleanup(func() { r.fs.Close() })
			r.do(r.save("new.txt", "first"))
			r.waitFor("first put", func() bool { return d.first.Load() != nil })
			holds, err := owner.Holds(bg)
			r.do(err)
			if len(holds) != 1 {
				t.Fatalf("initial holds: %v", holds)
			}
			id := holds[0].ID
			if mode == "shared" {
				other := *d.first.Load()
				other.Key, other.Session = api.NewKey(), "other"
				_, err = agent.Commit(bg, other)
				var held *api.Error
				if !errors.As(err, &held) || held.Hold != id {
					t.Fatalf("not shared: %v", err)
				}
			}
			if mode == "heard" {
				close(d.release)
				r.waitFor("hold", func() bool { return len(r.fs.Status().Problems) == 1 })
				r.do(r.fs.Close())
				r.open()
			}
			if mode != "edit" {
				r.do(r.remove("new.txt"))
			}
			if mode == "replace" || mode == "edit" {
				r.do(r.save("new.txt", "second"))
			}
			if mode == "reopen" {
				r.do(r.fs.Close())
				r.open()
			} else if mode != "heard" {
				close(d.release)
			}
			flush := func() int {
				ctx, cancel := context.WithTimeout(bg, 2*time.Second)
				defer cancel()
				return r.fs.Flush(ctx)
			}
			if mode == "missing" || mode == "shared" {
				r.waitFor("withdrawal attempt", func() bool { return d.attempts.Load() != 0 || r.fs.Status().Unsent == 0 })
				ctx, cancel := context.WithCancel(bg)
				cancel()
				if left := r.fs.Flush(ctx); left != 1 || d.attempts.Load() != 1 {
					t.Fatalf("unresolved: left %d, attempts %d", left, d.attempts.Load())
				}
				r.do(r.fs.Close())
				waiting, err := Waiting(r.dir)
				r.do(err)
				if !slices.Equal(waiting, []string{"new.txt"}) {
					t.Fatalf("waiting %v", waiting)
				}
				if mode == "shared" {
					_, err = apitest.Settle(bg, owner, id, true)
					r.do(err)
				}
				d.offline.Store(false)
				r.open()
			}
			wantLeft, wantPuts := 0, int32(1)
			if mode == "replace" || mode == "edit" {
				wantLeft, wantPuts = 1, 2
			}
			if left := flush(); left != wantLeft || d.bad.Load() || d.puts.Load() != wantPuts || d.attempts.Load() != 1 {
				t.Fatalf("left %d, bad %t, puts %d, lookups %d, attempts %d", left, d.bad.Load(), d.puts.Load(), d.lookups.Load(), d.attempts.Load())
			}
			if mode == "missing" && d.lookups.Load() != 2 {
				t.Fatalf("missing read-only recheck after lost withdrawal: %d", d.lookups.Load())
			}
			r.do(r.fs.Close())
			r.open()
			r.waitFor("news", r.fs.current.Load)
			holds, err = owner.Holds(bg)
			r.do(err)
			if len(holds) != wantLeft || len(holds) > 0 && holds[0].ID == id {
				t.Fatalf("remaining holds %v", holds)
			}
			want := map[string]string{}
			switch mode {
			case "approve", "shared":
				want["new.txt"] = "first"
			case "refuse":
			default:
				hash, err := d.first.Load().RequestHash()
				r.do(err)
				_, err = agent.Commit(bg, api.CommitRequest{Key: d.first.Load().Key, AnswerFor: hash[:]})
				var withdrawn *api.Error
				if !errors.As(err, &withdrawn) || withdrawn.Code != api.CodeForbidden || withdrawn.Withdrawn != id {
					t.Fatalf("missing withdrawal receipt: %v", err)
				}
			}
			equal(t, "drive", server(t, m), want)
			if mode == "replace" || mode == "edit" {
				want["new.txt"] = "second"
			}
			equal(t, "mount", r.tree(), want)
		})
	}
}
