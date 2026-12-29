package history

import (
	"fmt"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// The folder comes back in the first commit. What is left has to look as it did
// in the preview, or the plan refuses itself halfway.
func TestReviewCoversAFolderThatComesBackElsewhere(t *testing.T) {
	real := realDrives(t)
	files := func(d *drive, folder, text string) int64 {
		var ops []api.Op
		for i := range api.MaxOps {
			path := fmt.Sprintf("%s/f%04d", folder, i)
			e, _ := d.Stat(t.Context(), path)
			ops = append(ops, api.Op{Kind: api.OpPut, Path: path, Base: e.Rev, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}})
		}
		return d.commit(ops...)
	}
	for _, c := range []struct {
		name string
		run  func(d *drive, seq int64, o Options) (Result, error)
	}{
		{"restore", func(d *drive, seq int64, o Options) (Result, error) {
			return Restore(t.Context(), d, Moment{Path: "docs", AsOf: seq}, o)
		}},
		{"undo", func(d *drive, seq int64, o Options) (Result, error) {
			return Undo(t.Context(), d, Selection{Seqs: []int64{seq + 1, seq + 2, seq + 3}}, o)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := real(t)
			seq := files(d, "docs", "old")
			d.move("docs", "papers")
			files(d, "papers", "new")
			d.remove("papers")

			preview, err := c.run(d, seq, Options{DryRun: true, Review: new(string)})
			if err != nil || len(preview.Done) != api.MaxOps+1 {
				t.Fatalf("preview: %d steps, %v", len(preview.Done), err)
			}
			result, err := c.run(d, seq, Options{Review: &preview.Review})
			if err != nil || len(result.Commits) != 2 || !slices.Equal(result.Done, preview.Done) {
				t.Fatalf("commits %v, %d of %d done: %v", result.Commits, len(result.Done), len(preview.Done), err)
			}
			for _, s := range result.Done {
				if e := d.entry(s.Path); e.ID != s.ID {
					t.Fatalf("%s is %s, want %s", s.Path, e.ID, s.ID)
				}
			}
		})
	}
}
