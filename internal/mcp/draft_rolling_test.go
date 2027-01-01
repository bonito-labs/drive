package mcp

import (
	"context"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bonito-labs/drive/internal/api"
)

type folderDeletionDrive struct {
	api.Drive
	draftDrive
}

func (folderDeletionDrive) ReviewDraft(context.Context) (api.DraftReview, error) {
	r := api.DraftReview{Draft: api.Draft{ID: "draft", Changes: 3}}
	for i, path := range []string{"unknown", "single", "multiple"} {
		r.Changed = append(r.Changed, api.DraftChange{
			Kind: api.OpDelete, Entry: api.Entry{Kind: api.Folder, Path: path}, Files: i,
		})
	}
	return r, nil
}

func TestDraftReviewFolderDeletionCounts(t *testing.T) {
	c := &call{Context: t.Context(), d: folderDeletionDrive{}, s: &session{}}
	result, err := reviewDraft(c, reviewInput{})
	if err != nil {
		t.Fatal(err)
	}
	got := result.Content[0].(*sdk.TextContent).Text
	want := `delete "unknown"
delete "single" with 1 file
delete "multiple" with 2 files`
	if !strings.HasSuffix(got, want) {
		t.Fatalf("unexpected folder deletion counts:\n%s", got)
	}
}
