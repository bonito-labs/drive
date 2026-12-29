package server

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestSplitRuleHold(t *testing.T) {
	for _, backend := range []string{"HTTP", "memory"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			var open apitest.Open
			if backend == "HTTP" {
				open = whole(t)
			} else {
				m := apitest.NewMem("test")
				open = func(_ *testing.T, g apitest.Grant) api.Drive { return m.Open(g) }
			}
			owner := open(t, apitest.Grant{Actor: api.Actor{User: "usr_ada", Name: "Ada"}, Owner: true})
			agent := open(t, apitest.Grant{Actor: api.Actor{User: "usr_ada", Name: "Ada", Kind: api.AgentToken, Label: "agent"}})
			rules := func(effect api.Effect) {
				t.Helper()
				now, err := owner.Rules(ctx)
				if err == nil {
					_, err = owner.SetRules(ctx, api.Rules{Rev: now.Rev, Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActCreate}, Where: []string{"asks*"}, Effect: effect}}})
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			put := func(path string) api.Op {
				return api.Op{Kind: api.OpPut, Path: path, OnConflict: api.Copy, Content: &api.Content{Size: 1, Inline: []byte("x")}}
			}
			holds := 0
			send := func(q api.CommitRequest, want api.Code) {
				t.Helper()
				got, err := agent.Commit(ctx, q)
				if want == "" && err != nil || want != "" && (api.CodeOf(err) != want || len(got.Results) != 0) {
					t.Fatalf("want %q, got %+v, %v", want, got, err)
				}
				if want == api.CodeHeld {
					holds++
				}
				if list, err := owner.Holds(ctx); err != nil || len(list) != holds {
					t.Fatalf("want %d holds, got %+v, %v", holds, list, err)
				}
			}
			split := func(ops ...api.Op) api.CommitRequest {
				return api.CommitRequest{Key: api.NewKey(), Ops: ops, SplitRuleHold: true}
			}
			rules(api.RuleHold)

			send(split(put("a"), put("b")), "")
			for _, effect := range []api.Effect{api.RuleHold, api.RulePropose} {
				rules(effect)
				q := split(put("c"), put("asks-"+string(effect)))
				send(q, api.CodeRetryEach)
				send(q, api.CodeRetryEach)
				hash, err := q.RequestHash()
				if err != nil {
					t.Fatal(err)
				}
				look := api.CommitRequest{Key: q.Key, AnswerFor: hash[:]}
				send(look, api.CodeNotFound)
				// Without the wish it is the same request, and has one hold as before.
				q.SplitRuleHold = false
				send(q, api.CodeHeld)
				holds--
				send(look, api.CodeHeld)
			}
			rules(api.RuleRefuse)
			send(split(put("d"), put("asks-3")), api.CodeForbidden)
			rules(api.RuleHold)

			// These belong together or are only one file.
			a, err := owner.Stat(ctx, "a")
			if err != nil {
				t.Fatal(err)
			}
			edit := put("")
			edit.ID, edit.Base = a.ID, a.Rev
			mixed := split(edit, put("asks-6"))
			send(mixed, api.CodeRetryEach)
			mixed.SplitRuleHold = false
			send(mixed, api.CodeHeld)
			twice, there, moved := edit, put("asks-9"), put("asks-10")
			there.ID, there.Path = a.ID, "a"
			undo := split(put("e"), put("asks-7"))
			undo.Undoes = []int64{1}
			for _, q := range []api.CommitRequest{
				split(put("asks-4")),
				split(api.Op{Kind: api.OpMkdir, Path: "asks-5"}, put("asks-5/in")),
				split(edit, twice, put("asks-9")),
				split(there, put("A"), put("asks-9")),
				split(edit, put("a"), put("asks-11")), // an id and a path for the same file
				split(api.Op{Kind: api.OpMove, ID: a.ID, Base: a.Rev, To: "b2"}, moved),
				split(put("asks-8"), api.Op{Kind: api.OpDelete, ID: a.ID, Base: a.Rev}),
				undo,
			} {
				send(q, api.CodeHeld)
			}
		})
	}
}
