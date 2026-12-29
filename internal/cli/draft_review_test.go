package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func saveDraftReview(t *testing.T, d *desk) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "review.json")
	out := d.ok("draft", "show", "work", "--json").out
	if err := os.WriteFile(file, []byte(out), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestDraftAcceptSavedReview(t *testing.T) {
	d := newDesk(t)
	d.at("team", "a", "before")
	d.ok("draft", "new", "work")
	d.at("team/work", "a", "seen")
	file := saveDraftReview(t, d)
	d.ok("mv", "--drive", "team/work", "a", "moved")
	d.at("team/work", "a", "replacement")
	d.exits(ExitConflict, "review", "draft", "accept", "work", "--yes", "--review", file, "a")
	d.reads("team", "a", "before")
	d.exits(ExitNotFound, "nothing", "stat", "moved")

	d.at("team/work", "other", "later")
	file = saveDraftReview(t, d)
	d.exits(ExitFailed, "add --yes", "draft", "accept", "work", "--review", file)
	d.exits(ExitNotFound, "Nothing at missing", "draft", "accept", "work", "missing", "--review", file, "--yes")
	d.exits(0, "Accepted 2 changes", "draft", "accept", "team/work", "a", "--review", file, "--yes", "-m", "reviewed")
	d.reads("team", "a", "replacement")
	d.reads("team", "moved", "seen")
	d.exits(ExitNotFound, "nothing", "stat", "other")
	d.exits(ExitConflict, "review", "draft", "accept", "work", "--yes", "--review", file)
	d.exits(ExitNotFound, "nothing", "stat", "other")
}

func TestDraftAcceptReviewDoesNotRefresh(t *testing.T) {
	d := newDesk(t)
	d.ok("draft", "new", "work")
	d.at("team/work", "a", "draft")
	file := saveDraftReview(t, d)
	before := draftShown(t, d, "work")
	d.at("team", "b", "parent")
	d.exits(ExitConflict, "review", "draft", "accept", "work", "--yes", "--review", file)
	if r := draftShown(t, d, "work"); r.Base != before.Base || r.Seq != before.Seq || r.Behind != 1 {
		t.Fatalf("refusal updated the draft: %+v", r)
	}
	d.ok("draft", "update", "work")
	d.exits(ExitConflict, "review", "draft", "accept", "work", "--yes", "--review", file)
	file = saveDraftReview(t, d)
	d.ok("draft", "drop", "work")
	d.ok("draft", "reopen", "work")
	d.exits(ExitConflict, "review", "draft", "accept", "work", "--yes", "--review", file)
	file = saveDraftReview(t, d)
	d.ok("draft", "drop", "work")
	d.ok("draft", "new", "work")
	d.at("team/work", "a", "other draft")
	d.exits(ExitConflict, "review", "draft", "accept", "work", "--yes", "--review", file)
	d.exits(ExitNotFound, "nothing", "stat", "a")
}

func TestDraftAcceptReviewPartialJSON(t *testing.T) {
	d := newDesk(t)
	d.at("team", "a", "before\n")
	d.ok("draft", "new", "work")
	d.at("team/work", "a", "draft\n")
	d.at("team/work", "b", "clean\n")
	d.at("team", "a", "parent\n")
	d.exits(ExitConflict, "conflict", "draft", "update", "work")
	file := saveDraftReview(t, d)
	r := d.exits(ExitConflict, "", "draft", "accept", "work", "--yes", "--review", file, "--json")
	var done api.Acceptance
	if err := json.Unmarshal([]byte(r.out), &done); err != nil || done.Seq == 0 || done.Accepted != 1 || len(done.Left) != 1 || done.Left[0].Entry.Path != "a" || r.errOut != "" {
		t.Fatalf("partial acceptance: %+v", r)
	}
	d.reads("team", "a", "parent\n")
	d.reads("team", "b", "clean\n")
}

func TestDraftAcceptReviewRequiresIdentity(t *testing.T) {
	d := newDesk(t)
	d.ok("draft", "new", "work")
	d.at("team/work", "a", "draft")
	file := saveDraftReview(t, d)
	d.exits(ExitUsage, "one review file", "draft", "accept", "work", "--yes", "--review=")
	d.exits(ExitUsage, "one review file", "draft", "accept", "work", "--yes", "--review", file, "--review", file)
	raw := d.ok("draft", "show", "work", "--json").out
	for _, bad := range []string{
		raw + raw, "{}",
		strings.Replace(raw, `"opening":`, `"missing":`, 1),
		strings.Replace(raw, `"base":0`, `"base":null`, 1),
		strings.Replace(raw, `"round":0`, `"round":-1`, 1),
	} {
		if err := os.WriteFile(file, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		d.exits(ExitUsage, "draft show --json", "draft", "accept", "work", "--yes", "--review", file)
	}
	// A matching sequence and change list alone cannot identify an opening.
	for _, field := range []string{"opening", "round", "seq", "base"} {
		var fields map[string]any
		if err := json.Unmarshal([]byte(raw), &fields); err != nil {
			t.Fatal(err)
		}
		if field == "opening" {
			fields[field] = "another opening"
		} else {
			fields[field] = 42
		}
		data, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		d.exits(ExitConflict, "review", "draft", "accept", "work", "--yes", "--review", file)
	}
	d.exits(ExitNotFound, "nothing", "stat", "a")
	d.ok("draft", "accept", "work", "--yes", "--review", saveDraftReview(t, d))
	d.reads("team", "a", "draft")
}
