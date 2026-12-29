package cli

import (
	"encoding/json"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestDraftUpdateJSONConflict(t *testing.T) {
	d := newDesk(t)
	d.at("team", "notes.txt", "base\n")
	d.ok("draft", "new", "work")
	d.at("team/work", "notes.txt", "draft\n")

	update := func(status int) api.DraftReview {
		t.Helper()
		r := d.run("draft", "update", "--json", "work")
		var review api.DraftReview
		if err := json.Unmarshal([]byte(r.out), &review); err != nil {
			t.Fatalf("invalid JSON: %v, got %+v", err, r)
		}
		if r.status != status || len(review.Changed) != 1 || review.Changed[0].Entry.Path != "notes.txt" {
			t.Fatalf("want status %d and one change to notes.txt, got %+v", status, r)
		}
		return review
	}

	if update(0).Changed[0].Conflict != nil {
		t.Fatal("only the draft changed")
	}
	d.at("team", "notes.txt", "drive\n")
	conflict := update(ExitConflict).Changed[0].Conflict
	if conflict == nil || conflict.Path == "" {
		t.Fatal("the JSON review did not include the conflict copy")
	}
	d.exits(ExitConflict, "conflict  notes.txt", "draft", "update", "work")
	d.reads("team/work", "notes.txt", "draft\n")
	d.reads("team/work", conflict.Path, "drive\n")
	d.reads("team", "notes.txt", "drive\n")
}
