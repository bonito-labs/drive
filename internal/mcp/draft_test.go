package mcp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/server"
)

func TestDraftReviewRequest(t *testing.T) {
	for _, transport := range []string{"http", "stdio"} {
		t.Run(transport, func(t *testing.T) {
			ctx := t.Context()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			s, err := server.New(server.Config{Data: t.TempDir(), Name: "test", MCP: Handler})
			must(err)
			t.Cleanup(func() { s.Close() })
			web := httptest.NewServer(s)
			t.Cleanup(web.Close)
			made, err := s.Store.Setup(ctx, "Ada", "laptop")
			must(err)
			owner, err := s.Account(made.Secret)
			must(err)
			parent, err := owner.CreateDrive(ctx, "team")
			must(err)
			author, err := owner.CreateToken(ctx, api.TokenRequest{
				Kind: api.AgentToken, Label: "proofreader", Grants: []api.Grant{{Drive: parent.ID, Write: true}},
			})
			must(err)
			account := client.New(client.Config{URL: web.URL, Token: author.Secret})
			draft, err := account.(api.Drafts).CreateDraft(ctx, parent.ID, api.DraftRequest{Name: "proofs"})
			must(err)
			open := func(token api.NewToken) agent {
				t.Helper()
				if transport == "stdio" {
					d, err := client.New(client.Config{URL: web.URL, Token: token.Secret}).Open(ctx, draft.ID)
					must(err)
					return connect(t, d)
				}
				c := sdk.NewClient(&sdk.Implementation{Name: "proofreader", Version: "1"}, nil)
				cs, err := c.Connect(ctx, &sdk.StreamableClientTransport{
					Endpoint: web.URL + "/mcp?drive=" + url.QueryEscape(draft.ID), MaxRetries: -1,
					HTTPClient: &http.Client{Transport: withToken{"Bearer " + token.Secret}},
				}, nil)
				must(err)
				t.Cleanup(func() { cs.Close() })
				return agent{t, cs}
			}
			ownerDrafts := owner.(api.Drafts)
			review := func() api.DraftReview {
				t.Helper()
				r, err := ownerDrafts.ReviewDraft(ctx, draft.ID)
				must(err)
				return r
			}

			a := open(author)
			a.ok("write", in{"path": "plan.md", "content": "draft"}, "This is a draft")
			r := review()
			version := in{"seq": r.Seq, "round": r.Round}
			a.refused("ask_review", version, "review_draft")
			a.ok("review_draft", in{}, "plan.md", fmt.Sprintf("seq %d", r.Seq), "round 0")
			a.refused("ask_review", in{"seq": r.Seq}, "do not fit")
			a.refused("ask_review", in{"seq": r.Seq, "round": r.Round, "draft": parent.ID}, "do not fit")
			a.ok("write", in{"path": "notes.md", "content": "still editing"})
			a.refused("ask_review", version, "changed", "review_draft")
			if review().Asked != nil {
				t.Fatal("a stale request reached the reviewer")
			}

			a.refused("review_draft", in{"offset": 1}, "from the start")
			a.ok("review_draft", in{}, "2 changes", "notes.md")
			r = review()
			version = in{"seq": r.Seq, "round": r.Round}
			must(ownerDrafts.DropDraft(ctx, draft.ID))
			must(ownerDrafts.ReopenDraft(ctx, draft.ID))
			a.refused("ask_review", version, "changed", "review_draft")
			again := review()
			if again.Seq != r.Seq || again.Round == r.Round || again.Asked != nil {
				t.Fatal("an old round reached the reviewer")
			}
			version["round"] = again.Round
			a.refused("ask_review", version, "review_draft")
			a.ok("review_draft", in{}, fmt.Sprintf("round %d", again.Round))

			// A grant on just the draft cannot request a review on its parent.
			scoped, err := account.CreateToken(ctx, api.TokenRequest{
				Kind: api.SandboxToken, Label: "worker", Grants: []api.Grant{{Drive: draft.ID, Write: true}},
			})
			must(err)
			worker := open(scoped)
			worker.ok("review_draft", in{}, "notes.md")
			worker.refused("ask_review", version, "tell the user")
			if review().Asked != nil {
				t.Fatal("a draft-only grant reached the reviewer")
			}

			readonly, err := account.CreateToken(ctx, api.TokenRequest{
				Kind: api.SandboxToken, Label: "reader", Grants: []api.Grant{{Drive: draft.ID}},
			})
			must(err)
			reader := open(readonly)
			reader.ok("review_draft", in{}, "notes.md")
			tools, err := reader.ListTools(ctx, nil)
			must(err)
			for _, tool := range tools.Tools {
				if tool.Name == "ask_review" {
					t.Fatal("a read-only draft offered ask_review")
				}
			}

			a.ok("ask_review", version, "review")
			got := review()
			if got.Asked == nil || got.Asked.By.Kind != api.AgentToken || got.Asked.Seq != again.Seq || len(got.Changed) != 2 {
				t.Fatalf("owner did not see the request for this version: %+v", got.Asked)
			}
			d, err := owner.Open(ctx, parent.ID)
			must(err)
			info, err := d.Info(ctx)
			must(err)
			if info.Seq != parent.Seq {
				t.Fatal("asking for review changed the parent drive")
			}

			// A long draft can be reviewed in pages, all at the same version.
			work, err := account.Open(ctx, draft.ID)
			must(err)
			req := api.CommitRequest{Key: api.NewKey()}
			for i := range 100 {
				req.Ops = append(req.Ops, api.Op{Kind: api.OpMkdir, Path: fmt.Sprintf("a%02d", i)})
			}
			_, err = work.Commit(ctx, req)
			must(err)
			a.ok("review_draft", in{}, "102 changes", "a00", "offset 100")
			a.ok("review_draft", in{"offset": 100}, "notes.md", "plan.md")
			a.refused("review_draft", in{"offset": -1}, "offset")
		})
	}
}
