package server

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
)

func TestDropUnusedDraft(t *testing.T) {
	x := open(t)
	ctx := t.Context()
	token, err := x.boss.CreateToken(ctx, api.TokenRequest{Kind: api.AgentToken, Label: "reviewer"})
	x.must(err)
	agent := client.New(x.as(token.Secret))
	cleaner := agent.(api.DraftCleaner)
	drafts := x.boss.(api.Drafts)
	empty, err := agent.(api.Drafts).CreateDraft(ctx, x.drive.ID, api.DraftRequest{Name: "reading"})
	x.must(err)
	x.must(cleaner.DropUnusedDraft(ctx, empty.ID))
	if _, err := drafts.ReviewDraft(ctx, empty.ID); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("unused draft still open or unexpected error: %v", err)
	}
	x.must(drafts.ReopenDraft(ctx, empty.ID))
	x.must(cleaner.DropUnusedDraft(ctx, empty.ID))
	_, err = drafts.ReviewDraft(ctx, empty.ID)
	x.must(err)

	id, seq := x.draftWithWork(agent)
	x.must(cleaner.DropUnusedDraft(ctx, id))
	review, err := drafts.ReviewDraft(ctx, id)
	x.must(err)
	if review.Seq != seq || len(review.Changed) != 1 {
		t.Fatalf("cleanup changed a working draft: %+v", review)
	}
}
