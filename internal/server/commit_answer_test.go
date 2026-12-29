package server

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/client"
)

// A mount that has since deleted a file can ask what its first save did
// without making that file if the request never arrived.
func TestRecordedAnswer(t *testing.T) {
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
			owner := apitest.Grant{Actor: api.Actor{User: "usr_ada", Name: "Ada", Label: "desktop", Kind: api.DeviceToken}, Owner: true}
			d := open(t, owner)
			other := owner
			other.Actor.Label = "laptop"
			laptop := open(t, other)
			other.Actor.Label, other.Actor.Kind, other.ReadOnly = "reader", api.AgentToken, true
			reader := open(t, other)
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			refused := func(d api.Drive, r api.CommitRequest, want api.Code) string {
				t.Helper()
				result, err := d.Commit(ctx, r)
				var refusal *api.Error
				if !errors.As(err, &refusal) || refusal.Code != want || result.Seq != 0 || len(result.Results) != 0 {
					t.Fatalf("want %s, got %+v, %v", want, result, err)
				}
				if (refusal.Hold != "") != (want == api.CodeHeld) {
					t.Fatalf("%s with hold %q", want, refusal.Hold)
				}
				return refusal.Hold
			}
			ask := func(r api.CommitRequest) api.CommitRequest {
				t.Helper()
				hash, err := r.RequestHash()
				must(err)
				return api.CommitRequest{Key: r.Key, AnswerFor: hash[:]}
			}

			stamp := time.Unix(1700000000, 123).UTC()
			req := api.CommitRequest{Key: api.NewKey(), Session: "before", Ops: []api.Op{
				{Kind: api.OpMkdir, Path: "box"},
				{Kind: api.OpPut, Path: "box/a", ModTime: &stamp, Content: &api.Content{Size: 1, Inline: []byte("a")}},
			}}
			query := ask(req)
			refused(d, query, api.CodeNotFound)
			refused(d, api.CommitRequest{Key: req.Key, AnswerFor: []byte("short")}, api.CodeInvalid)
			bad := query
			bad.Ops = req.Ops
			refused(d, bad, api.CodeInvalid)
			saved, err := d.Commit(ctx, req)
			must(err)
			if saved.Seq != 1 || len(saved.Results) != 2 || saved.Results[1].Outcome != api.Applied {
				t.Fatalf("save: %+v", saved)
			}
			refused(laptop, query, api.CodeNotFound)
			refused(reader, query, api.CodeForbidden)
			different := req
			different.Session = "after"
			refused(d, ask(different), api.CodeKeyReused)
			refused(d, bad, api.CodeInvalid)
			_, err = d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: saved.Results[0].Entry.ID, Base: saved.Seq}}})
			must(err)
			again, err := d.Commit(ctx, query)
			must(err)
			if !reflect.DeepEqual(again, saved) {
				t.Errorf("got %+v, want original answer %+v", again, saved)
			}
			info, err := d.Info(ctx)
			must(err)
			if _, err := d.Stat(ctx, "box"); api.CodeOf(err) != api.CodeNotFound || info.Seq != 2 {
				t.Errorf("box returned or history changed: %v, seq %d", err, info.Seq)
			}

			// Looking up an undecided request neither approves it nor asks twice.
			grant := apitest.Grant{Actor: api.Actor{User: "usr_ada", Name: "Ada", Kind: api.AgentToken, Label: "agent"}}
			agent := open(t, grant)
			before, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: "other"}}})
			must(err)
			grant.Prefix = "other"
			scoped := open(t, grant)
			_, err = d.SetRules(ctx, api.Rules{Rules: []api.Rule{{ID: "ask-first"}}})
			must(err)
			for _, allow := range []bool{false, true} {
				req.Key = api.NewKey()
				query = ask(req)
				refused(agent, query, api.CodeNotFound)
				id := refused(agent, req, api.CodeHeld)
				if got := refused(agent, query, api.CodeHeld); got != id {
					t.Fatalf("lookup returned hold %q, want %q", got, id)
				}
				wrong := query
				wrong.Key = api.NewKey()
				refused(agent, wrong, api.CodeNotFound)
				// Reusing the caller's buffer must not change which request waits.
				req.Ops[1].Content.Inline[0] = 'b'
				refused(agent, ask(req), api.CodeKeyReused)
				req.Ops[1].Content.Inline[0] = 'a'
				refused(laptop, query, api.CodeNotFound)
				refused(reader, query, api.CodeForbidden)
				refused(scoped, query, api.CodeNotFound)
				if got := refused(agent, query, api.CodeHeld); got != id {
					t.Fatalf("second lookup returned hold %q, want %q", got, id)
				}
				info, err := d.Info(ctx)
				must(err)
				if _, err := d.Stat(ctx, "box"); api.CodeOf(err) != api.CodeNotFound || info.Seq != before.Seq {
					t.Fatalf("lookup changed the drive: %v, seq %d", err, info.Seq)
				}
				holds, err := d.Holds(ctx)
				must(err)
				if len(holds) != 1 || holds[0].ID != id || holds[0].Commits != 1 {
					t.Fatalf("holds: %+v", holds)
				}
				detail, err := d.Held(ctx, holds[0].ID)
				must(err)
				_, err = d.SettleHold(ctx, holds[0].ID, allow, detail.Mark)
				must(err)
				refused(scoped, query, api.CodeNotFound)
				if !allow {
					refused(agent, query, api.CodeForbidden)
					continue
				}
				got, err := agent.Commit(ctx, query)
				must(err)
				if got.Seq != before.Seq+1 || len(got.Results) != 2 || got.Results[1].Outcome != api.Applied {
					t.Errorf("approved: %+v", got)
				}
			}
		})
	}
}

func TestLookingUpAnAnswerDoesNotReportAnotherSave(t *testing.T) {
	l := newLinking(t)
	ctx := t.Context()
	owner := client.New(client.Config{URL: l.url, Token: l.owner})
	me, err := owner.Me(ctx)
	if err != nil {
		t.Fatal(err)
	}
	token, err := l.server.Store.Issue(ctx, me.User.ID, api.TokenRequest{Kind: api.AgentToken, Label: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	info, err := l.drive.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := client.New(client.Config{URL: l.url, Token: token.Secret}).Open(ctx, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMkdir, Path: "notes"}}}
	if _, err := agent.Commit(ctx, r); err != nil {
		t.Fatal(err)
	}
	before := l.working(l.owner, info.ID)
	if len(before) != 1 || len(before[0].Files) != 1 {
		t.Fatalf("before: %+v", before)
	}
	hash, err := r.RequestHash()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Commit(ctx, api.CommitRequest{Key: r.Key, AnswerFor: hash[:]}); err != nil {
		t.Fatal(err)
	}
	after := l.working(l.owner, info.ID)
	if len(after) != 1 || !reflect.DeepEqual(before[0].Files, after[0].Files) {
		t.Errorf("before %+v, after %+v", before, after)
	}
}
