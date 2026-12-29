package server

import (
	"errors"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// A mount can learn that its create was approved only after another writer
// has claimed the same version. Only the drive can see both claims.
func TestTakeBackSharedSave(t *testing.T) {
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
			_, err := owner.SetRules(ctx, api.Rules{Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActCreate}, Effect: api.RuleHold}}})
			if err != nil {
				t.Fatal(err)
			}
			for _, mode := range []string{"together", "later", "retry", "changed", "folder"} {
				t.Run(mode, func(t *testing.T) {
					file := mode + "/file"
					save := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: file, Content: &api.Content{Size: 1, Inline: []byte("x")}}}}
					waiting := func(r api.CommitRequest) string {
						t.Helper()
						_, err := writer.Commit(ctx, r)
						var e *api.Error
						if !errors.As(err, &e) || e.Code != api.CodeHeld || e.Hold == "" {
							t.Fatalf("expected pending, got %v", err)
						}
						return e.Hold
					}
					id := waiting(save)
					other := save
					other.Key = api.NewKey()
					switch mode {
					case "retry":
						other = save
					case "later":
					default:
						if waiting(other) != id {
							t.Fatal("identical requests were not grouped")
						}
					}
					if _, err := apitest.Settle(ctx, owner, id, true); err != nil {
						t.Fatal(err)
					}
					if _, err := writer.Commit(ctx, other); err != nil {
						t.Fatal(err)
					}
					e, err := owner.Stat(ctx, file)
					if err != nil {
						t.Fatal(err)
					}
					if mode == "changed" {
						edit := api.Op{Kind: api.OpPut, ID: e.ID, Base: e.Rev, Content: &api.Content{Size: 1, Inline: []byte("y")}}
						res, err := writer.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{edit}})
						if err != nil {
							t.Fatal(err)
						}
						e = res.Results[0].Entry
					}
					if mode == "folder" {
						e, err = owner.Stat(ctx, mode)
						if err != nil {
							t.Fatal(err)
						}
					}
					del := api.CommitRequest{Key: api.NewKey(), Deletes: api.GuardHold, Ops: []api.Op{{Kind: api.OpDelete, ID: e.ID, Path: e.Path, Base: e.Rev}}}
					if mode == "retry" || mode == "changed" {
						if _, err := writer.Commit(ctx, del); err != nil {
							t.Fatal(err)
						}
						if _, err := owner.Stat(ctx, file); api.CodeOf(err) != api.CodeNotFound {
							t.Fatal("sole save was not removed", err)
						}
						return
					}
					hold := waiting(del)
					if _, err := owner.Stat(ctx, file); err != nil {
						t.Fatal(err)
					}
					if _, err := apitest.Settle(ctx, owner, hold, false); err != nil {
						t.Fatal(err)
					}
				})
			}
		})
	}
}
