package history

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestRestoreFolderCopyNeedsAMoment(t *testing.T) {
	on(t, "deleted folder revision", func(t *testing.T, d *drive) {
		first := d.write("docs/p", "old")
		d.write("docs/p", "new")
		d.remove("docs")
		trash := func() string {
			page, err := d.List(t.Context(), api.ListOptions{Deleted: true})
			if err != nil || len(page.Entries) != 1 {
				t.Fatalf("expected one deleted folder, got %d: %v", len(page.Entries), err)
			}
			return page.Entries[0].ID
		}
		before, original := d.tree(), trash()
		for _, dry := range []bool{true, false} {
			result, err := Restore(t.Context(), d, Moment{Path: "docs", To: "copy", Rev: first}, Options{DryRun: dry})
			if api.CodeOf(err) != api.CodeInvalid || !strings.Contains(err.Error(), "moment") || len(result.Commits) > 0 || d.tree() != before || trash() != original {
				t.Errorf("dry %v: got %v, %d commits, tree %s", dry, err, len(result.Commits), d.tree())
			}
		}
		if _, err := Restore(t.Context(), d, Moment{Path: "docs", To: "historical", AsOf: first}, Options{}); err != nil {
			t.Fatal(err)
		}
		d.want("historical/\nhistorical/p \"old\"\n")
		if trash() != original {
			t.Fatal("copy consumed trash")
		}
		if _, err := Restore(t.Context(), d, Moment{Path: "docs", To: "current"}, Options{}); err != nil {
			t.Fatal(err)
		}
		d.want("current/\ncurrent/p \"new\"\nhistorical/\nhistorical/p \"old\"\n")
	})
}
