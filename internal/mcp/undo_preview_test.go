package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

func previewArgs(t *testing.T, preview string) in {
	t.Helper()
	var follow in
	for line := range strings.SplitSeq(preview, "\n") {
		if strings.HasPrefix(line, "{") {
			if err := json.Unmarshal([]byte(line), &follow); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	if follow == nil {
		t.Fatalf("no arguments for the reviewed commits in %q", preview)
	}
	return follow
}

func TestUndoPreviewRejectsChangedRevision(t *testing.T) {
	d, a := pair(t)
	put(t, d, "draft.md", "draft")
	a.ok("move", in{"from": "draft.md", "to": "report.md"})
	follow := previewArgs(t, a.ok("undo", in{"session": "me"}, "draft.md"))
	put(t, d, "report.md", "finished")
	a.refused("undo", follow, "Review it again")
	want(t, content(t, d, "report.md"), "finished")
	want(t, content(t, d, "draft.md"), "(not_found)")
	fresh := previewArgs(t, a.ok("undo", in{"seqs": follow["seqs"]}, "draft.md"))
	a.ok("undo", fresh, "Undone, 1 change")
	want(t, content(t, d, "draft.md"), "finished")
}

func TestUndoPreviewGivesExactCommits(t *testing.T) {
	d, a := pair(t)
	a.ok("write", in{"path": "reviewed.md", "content": "draft"})
	put(t, d, "other.md", "keep")
	a.ok("write", in{"path": "reviewed.md", "content": "final"})
	preview := a.ok("undo", in{"session": "me"}, "Nothing is changed yet", "reviewed.md", "other programs using the same folder")
	want(t, content(t, d, "reviewed.md"), "final")

	follow := previewArgs(t, preview)
	want(t, follow["seqs"], []int64{1, 3})
	want(t, follow["apply"], true)
	for i := range 25 {
		a.ok("write", in{"path": fmt.Sprintf("later-%d.md", i), "content": "later"})
	}
	a.ok("undo", follow, "Undone, 1 change")
	want(t, content(t, d, "reviewed.md"), "(not_found)")
	want(t, content(t, d, "other.md"), "keep")
	for i := range 25 {
		want(t, content(t, d, fmt.Sprintf("later-%d.md", i)), "later")
	}
}

func TestUndoReviewRequiresExactCommits(t *testing.T) {
	d, a := pair(t)
	a.ok("write", in{"path": "mine.md", "content": "one"})
	put(t, d, "other.md", "two")
	follow := previewArgs(t, a.ok("undo", in{"session": "me"}, "mine.md"))
	review, _ := follow["review"].(string)
	if review == "" {
		t.Fatal("preview omitted the review ID")
	}
	a.refused("undo", in{"seqs": []int64{2}, "apply": true, "review": review}, "Review it again")
	a.refused("undo", in{"session": "me", "apply": true, "review": review}, "with seqs")
	a.refused("undo", in{"seqs": follow["seqs"], "apply": true, "review": ""}, "review ID")
	a.refused("undo", in{"seqs": follow["seqs"], "review": review}, "apply set to true")
	want(t, content(t, d, "mine.md"), "one")
	want(t, content(t, d, "other.md"), "two")

	// An explicit direct undo without a preview still works.
	a.ok("undo", in{"seqs": []int64{1}, "apply": true}, "Undone, 1 change")
	want(t, content(t, d, "mine.md"), "(not_found)")
}

func TestUndoApplySessionIncludesLaterCommits(t *testing.T) {
	d, a := pair(t)
	a.ok("write", in{"path": "first.md", "content": "one"})
	a.ok("undo", in{"session": "me"}, "include later commits")
	a.ok("write", in{"path": "later.md", "content": "two"})
	a.ok("undo", in{"session": "me", "apply": true}, "Undone, 2 changes")
	want(t, content(t, d, "first.md"), "(not_found)")
	want(t, content(t, d, "later.md"), "(not_found)")
}

func TestUndoPreviewNeverOffersPartialArguments(t *testing.T) {
	done := history.Result{Seqs: []int64{1}, Review: "review", Left: []history.Step{{Path: "changed.md"}}}
	want(t, strings.Contains(undoPreview(done), "{"), false)
	done.Done = []history.Step{{Path: "reviewed.md"}}
	done.Review = ""
	want(t, strings.Contains(undoPreview(done), "{"), false)
	done.Review = "review"
	done.Seqs = make([]int64, api.MaxUndoes)
	for i := range done.Seqs {
		done.Seqs[i] = int64(i + 100000)
	}
	got := undoPreview(done)
	want(t, strings.Contains(got, "fewer commits"), true)
	want(t, strings.Contains(got, "{"), false)
}
