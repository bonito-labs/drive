package server

import (
	"errors"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// One writer saving a new edit may take back its own request, but cannot
// decide the previous one for another writer who asked for the same edit.
func TestTakeBackSharedEdit(t *testing.T) {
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
			owner := open(t, apitest.Grant{Owner: true, Actor: api.Actor{User: "usr_ada", Name: "Ada"}})
			writer := open(t, apitest.Grant{Actor: api.Actor{User: "usr_ada", Name: "Ada", Kind: api.AgentToken, Label: "writer"}})
			put := api.Op{Kind: api.OpPut, Path: "plan", Content: &api.Content{Size: 1, Inline: []byte("x")}}
			first, err := owner.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = owner.SetRules(ctx, api.Rules{Rules: []api.Rule{{ID: "ask-first"}}})
			if err != nil {
				t.Fatal(err)
			}
			put.ID, put.Base = first.Results[0].Entry.ID, first.Seq
			ask := func(session, text string) (api.CommitRequest, string) {
				t.Helper()
				put.Content = &api.Content{Size: 1, Inline: []byte(text)}
				req := api.CommitRequest{Key: api.NewKey(), Session: session, Ops: []api.Op{put}}
				_, err := writer.Commit(ctx, req)
				var e *api.Error
				if !errors.As(err, &e) || e.Code != api.CodeHeld || e.Hold == "" {
					t.Fatalf("expected a pending edit, got %v", err)
				}
				return req, e.Hold
			}
			a, shared := ask("one", "A")
			b, same := ask("two", "A")
			_, own := ask("one", "B")
			if shared != same || shared == own {
				t.Fatal("expected one shared A and one independent B")
			}
			if _, err := writer.SettleHold(ctx, shared, false, ""); api.CodeOf(err) != api.CodeForbidden {
				t.Fatalf("sender could refuse both requests: %v", err)
			}
			if _, err := writer.SettleHold(ctx, own, false, ""); err != nil {
				t.Fatal(err)
			}
			if _, err := apitest.Settle(ctx, owner, shared, true); err != nil {
				t.Fatal(err)
			}
			e, err := owner.Stat(ctx, put.Path)
			if err != nil || e.ID != put.ID || e.Rev != first.Seq+1 || e.CID != api.HashBlock([]byte("A")) {
				t.Fatal(e, err)
			}
			for _, req := range []api.CommitRequest{a, b} {
				res, err := writer.Commit(ctx, req)
				if err != nil || len(res.Results) != 1 || res.Results[0].Outcome != api.Applied || res.Results[0].Entry != e {
					t.Fatalf("%s got %+v, %v", req.Session, res, err)
				}
			}
		})
	}
}
