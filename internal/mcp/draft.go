package mcp

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/bonito-labs/drive/internal/api"
)

// Agents can review and ask about the open draft only. They cannot pick a
// different draft, update it from the drive or accept it.
type draftDrive interface {
	ReviewDraft(context.Context) (api.DraftReview, error)
	AskDraft(context.Context, api.AskRequest) error
}

func canReview(d api.Drive, info api.DriveInfo) bool {
	_, ok := d.(draftDrive)
	return ok && info.Draft != ""
}

type draftVersion struct {
	id         string
	seq, round int64
}

type reviewInput struct {
	Offset int `json:"offset,omitempty" jsonschema:"skip this many changes to see the next page"`
}

type askInput struct {
	Seq   int64 `json:"seq" jsonschema:"seq from review_draft"`
	Round int64 `json:"round" jsonschema:"round from review_draft, including 0"`
}

func init() {
	define("review_draft", "List what this draft changes. Read the files to check the edits.", false, reviewDraft)
	define("ask_review", "If you created this draft, ask a person to review the version you saw in review_draft. This does not accept it.", true, askReview)
}

func reviewDraft(c *call, in reviewInput) (*sdk.CallToolResult, error) {
	d, ok := c.d.(draftDrive)
	if !ok {
		return nil, failf("This connection cannot review drafts.")
	}
	r, err := d.ReviewDraft(c)
	if err != nil {
		return nil, err
	}
	if in.Offset < 0 || in.Offset > len(r.Changed) {
		return nil, failf("Use an offset from 0 to %d.", len(r.Changed))
	}
	version := draftVersion{r.ID, r.Seq, r.Round}
	if in.Offset > 0 && !c.s.reviewedDraft(version) {
		return nil, failf("Use review_draft from the start to see this version.")
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Draft %s, seq %d, round %d. %s.", quoted(r.Name), r.Seq, r.Round, plural(r.Changes, "change", "changes"))
	if r.Behind > 0 {
		fmt.Fprintf(&b, " This draft is %s behind the drive.", plural(int(r.Behind), "commit", "commits"))
	}
	for i, change := range r.Changed[in.Offset:] {
		if i == 100 || b.Len() >= maxText-maxLine {
			fmt.Fprintf(&b, "\nUse review_draft with offset %d to see more.", in.Offset+i)
			break
		}
		fmt.Fprintf(&b, "\n%s ", change.Kind)
		if change.Was != nil && change.Was.Path != change.Entry.Path {
			fmt.Fprintf(&b, "%s → ", quoted(change.Was.Path))
		}
		b.WriteString(quoted(change.Entry.Path))
		if change.Files > 0 {
			fmt.Fprintf(&b, " with %s", plural(change.Files, "file", "files"))
		}
		if change.Conflict != nil {
			fmt.Fprintf(&b, " conflicts with %s", quoted(change.Conflict.Path))
		}
		if change.Reason != "" {
			fmt.Fprintf(&b, " (%s)", quoted(change.Reason))
		}
	}
	if in.Offset == 0 {
		c.s.sawDraft(version)
	}
	return textResult(b.String())
}

func askReview(c *call, in askInput) (*sdk.CallToolResult, error) {
	d, ok := c.d.(draftDrive)
	if !ok {
		return nil, failf("This connection cannot request reviews.")
	}
	// The drive may have been opened again since review_draft.
	info, err := c.d.Info(c)
	if err != nil {
		return nil, err
	}
	if info.Draft == "" || !c.s.reviewedDraft(draftVersion{info.ID, in.Seq, in.Round}) {
		return nil, failf("Use review_draft first, then pass the seq and round it showed.")
	}
	if err := d.AskDraft(c, api.AskRequest{Seq: in.Seq, Round: in.Round}); err != nil {
		if api.CodeOf(err) == api.CodeStale {
			return nil, failf("This draft changed. Run review_draft again before asking for a review.")
		}
		return nil, err
	}
	return textResult(fmt.Sprintf("Asked for a review of seq %d, round %d. The drive is unchanged.", in.Seq, in.Round))
}
