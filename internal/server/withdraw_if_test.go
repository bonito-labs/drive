package server

import (
	"errors"
	"reflect"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestWithdrawIf(t *testing.T) {
	for _, backend := range []string{"HTTP", "memory"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			var open apitest.Open
			if backend == "HTTP" {
				open = whole(t)
			} else {
				m := apitest.NewMem("test")
				open = func(_ *testing.T, g apitest.Grant) api.Drive { return m.Open(g) }
			}
			owner := open(t, apitest.Grant{Actor: api.Actor{User: "usr_ada", Name: "Ada"}, Owner: true})
			g := apitest.Grant{Actor: api.Actor{User: "usr_ada", Name: "Ada", Kind: api.AgentToken, Label: "agent"}}
			// A wrapper exposing just Drive must be enough.
			agent := struct{ api.Drive }{open(t, g)}
			other := open(t, g)
			info, err := agent.Info(ctx)
			must(err)
			_, err = owner.SetRules(ctx, api.Rules{Rules: []api.Rule{{ID: "ask-first"}}})
			must(err)
			put := func(path string) api.Op {
				return api.Op{Kind: api.OpPut, Path: path, OnConflict: api.Copy, Content: &api.Content{Size: 1, Inline: []byte("x")}}
			}
			check := func(r api.CommitRequest, code api.Code, id, withdrawn string) *api.Error {
				t.Helper()
				got, err := agent.Commit(ctx, r)
				var e *api.Error
				if !errors.As(err, &e) || e.Code != code || e.Hold != id || e.Withdrawn != withdrawn || got.Seq != 0 || len(got.Results) != 0 {
					t.Fatalf("want %s hold %q withdrawn %q, got %+v, %#v", code, id, withdrawn, got, err)
				}
				return e
			}
			ask := func(r api.CommitRequest) api.CommitRequest {
				t.Helper()
				hash, err := r.RequestHash()
				must(err)
				_, err = agent.Commit(ctx, r)
				var e *api.Error
				if !errors.As(err, &e) || e.Code != api.CodeHeld || e.Hold == "" {
					t.Fatalf("pending: %v", err)
				}
				q := api.CommitRequest{Key: r.Key, AnswerFor: hash[:]}
				check(q, api.CodeHeld, e.Hold, "")
				q.WithdrawIf = &api.SaveWithdrawal{Epoch: info.Epoch, Hold: e.Hold}
				for i := range r.Ops {
					q.WithdrawIf.Obsolete = append(q.WithdrawIf.Obsolete, i+1)
				}
				return q
			}
			single := ask(api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put("single")}})
			check(single, api.CodeForbidden, "", single.WithdrawIf.Hold)

			r := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put("keep"), put("drop")}}
			pair := ask(r)
			id := pair.WithdrawIf.Hold
			plain := api.CommitRequest{Key: pair.Key, AnswerFor: pair.AnswerFor}
			detail, err := owner.Held(ctx, id)
			must(err)
			// A preview belongs to its reader. Editing its buffers cannot
			// change which save the sender can still look up or withdraw.
			detail.Commits[0].Ops[0].Content.Inline[0] = 'y'
			check(plain, api.CodeHeld, id, "")
			for _, list := range [][]int{{1}, {2}, {1, 1}, {1, 3}, {2, 1}, {1, 2, 3}} {
				bad := pair
				bad.WithdrawIf = &api.SaveWithdrawal{Epoch: info.Epoch, Hold: id, Obsolete: list}
				check(bad, api.CodeHeld, id, "")
			}
			bad := pair
			bad.WithdrawIf = &api.SaveWithdrawal{Epoch: info.Epoch, Hold: "other", Obsolete: []int{1, 2}}
			check(bad, api.CodeHeld, id, "")
			bad.WithdrawIf.Hold = id
			bad.WithdrawIf.Epoch = "old"
			check(bad, api.CodeStale, "", "")
			bad.WithdrawIf.Epoch = ""
			check(bad, api.CodeInvalid, "", "")
			bad = pair
			bad.Key = api.NewKey()
			check(bad, api.CodeNotFound, "", "")
			bad = pair
			bad.AnswerFor = make([]byte, 32)
			check(bad, api.CodeKeyReused, "", "")
			bad = pair
			bad.Ops = r.Ops
			check(bad, api.CodeInvalid, "", "")
			bad.AnswerFor = nil
			check(bad, api.CodeInvalid, "", "")
			want := api.CodeNotFound
			if backend == "memory" {
				want = api.CodeHeld // identical grants share lookups, but only the submitting view can withdraw
			}
			if _, err := other.Commit(ctx, pair); api.CodeOf(err) != want {
				t.Fatalf("second caller: %v", err)
			}
			check(plain, api.CodeHeld, id, "")

			// Only now is the whole original request obsolete.
			keep := ask(api.CommitRequest{Key: api.NewKey(), Ops: r.Ops[:1]})
			check(pair, api.CodeForbidden, "", id).Withdrawn = ""
			for _, retry := range []api.CommitRequest{pair, plain, r} {
				check(retry, api.CodeForbidden, "", id)
			}
			if _, err := owner.SettleHold(ctx, id, true, detail.Mark); api.CodeOf(err) != api.CodeNotFound {
				t.Fatalf("late approval: %v", err)
			}
			_, err = apitest.Settle(ctx, owner, keep.WithdrawIf.Hold, true)
			must(err)
			got, err := agent.Commit(ctx, keep)
			must(err)
			if len(got.Results) != 1 || got.Results[0].Entry.Path != "keep" || got.Results[0].Outcome != api.Applied {
				t.Fatalf("survivor: %+v", got)
			}
			if _, err := owner.Stat(ctx, "drop"); api.CodeOf(err) != api.CodeNotFound {
				t.Fatalf("drop: %v", err)
			}

			r = api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put("shared")}}
			a := ask(r)
			id = a.WithdrawIf.Hold
			detail, err = owner.Held(ctx, id)
			must(err)
			r.Key, r.Session = api.NewKey(), "other"
			b := ask(r)
			for _, q := range []api.CommitRequest{a, b} {
				check(q, api.CodeHeld, id, "")
			}
			_, err = owner.SettleHold(ctx, id, true, detail.Mark)
			must(err)
			first, err := agent.Commit(ctx, a)
			must(err)
			second, err := agent.Commit(ctx, b)
			must(err)
			if first.Seq == 0 || !reflect.DeepEqual(first, second) {
				t.Fatal("shared approval lost")
			}

			mixed := ask(api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: "box"}, put("box/file")}})
			check(mixed, api.CodeHeld, mixed.WithdrawIf.Hold, "")
			_, err = owner.SettleHold(ctx, mixed.WithdrawIf.Hold, false, "")
			must(err)
			check(mixed, api.CodeForbidden, "", "")
		})
	}
}
