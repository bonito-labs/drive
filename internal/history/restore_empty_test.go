package history

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestRestoreMomentToKeepsEmptyFolders(t *testing.T) {
	on(t, "empty folders", func(t *testing.T, d *drive) {
		d.write("docs/a", "old")
		seq := d.commit(api.Op{Kind: api.OpMkdir, Path: "docs/nest/empty"})
		d.remove("docs")
		d.as(bob).write("docs/a", "new")
		m := Moment{Path: "docs", AsOf: seq, To: "fresh"}
		before := d.tree()
		for _, dry := range []bool{true, false} {
			got, err := Restore(t.Context(), d, m, Options{DryRun: dry})
			if err != nil || len(got.Left) != 0 || len(got.Done) != 2 || got.Done[1].Path != "fresh/nest/empty" {
				t.Fatalf("dry %v: %+v, %v", dry, got, err)
			}
			if dry {
				d.want(before)
			}
		}
		d.want(before + "fresh/\nfresh/a \"old\"\nfresh/nest/\nfresh/nest/empty/\n")
		before = d.tree()
		got, err := Restore(t.Context(), d, m, Options{})
		if err != nil || len(got.Commits)+len(got.Done)+len(got.Left) != 0 {
			t.Fatalf("repeat: %+v, %v", got, err)
		}
		d.want(before)
	})
}

func TestRestoreEmptyFolderToOccupiedFile(t *testing.T) {
	on(t, "occupied destination", func(t *testing.T, d *drive) {
		seq := d.commit(api.Op{Kind: api.OpMkdir, Path: "empty"})
		d.write("taken", "keep")
		before := d.tree()
		got, err := Restore(t.Context(), d, Moment{Path: "empty", AsOf: seq, To: "taken"}, Options{})
		if err != nil || len(got.Left) != 1 || got.Left[0].Path != "taken" || len(got.Commits) != 0 {
			t.Fatalf("conflict: %+v, %v", got, err)
		}
		d.want(before)
	})
}
