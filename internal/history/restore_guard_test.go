package history

import (
	"slices"
	"testing"
)

func TestRestoreBlockedSource(t *testing.T) {
	on(t, "a renamed folder inside a blocked branch", func(t *testing.T, d *drive) {
		d.write("project/index", "old")
		d.write("project/draft/plan", "first")
		seq := d.write("archive/photos/cover", "cover")
		d.move("archive/photos", "project/gallery")
		d.move("project/draft", "project/gallery/renamed")
		d.as(bob).write("project/gallery/renamed/plan", "edited")
		d.as(bob).write("project/gallery/renamed/note", "keep")
		d.as(bob).write("archive/Photos/notes", "occupied")
		d.as(bob).write("project/Draft/notes", "replacement")
		d.write("project/index", "new")

		m := Moment{Path: "project", AsOf: seq, Exact: true}
		preview, err := Restore(t.Context(), d, m, Options{DryRun: true, Review: new(string)})
		if err != nil {
			t.Fatal(err)
		}
		result, err := Restore(t.Context(), d, m, Options{Review: &preview.Review})
		if err != nil || !slices.Equal(preview.Done, result.Done) || !slices.Equal(preview.Left, result.Left) {
			t.Fatalf("preview %+v, apply %+v, %v", preview, result, err)
		}
		if steps(result.Done) != "reverted project/index" || len(result.Left) == 0 {
			t.Errorf("done %s, left %s", steps(result.Done), steps(result.Left))
		}
		d.want("archive/\narchive/Photos/\narchive/Photos/notes \"occupied\"\n" +
			"project/\nproject/Draft/\nproject/Draft/notes \"replacement\"\nproject/gallery/\nproject/gallery/cover \"cover\"\nproject/gallery/renamed/\n" +
			"project/gallery/renamed/note \"keep\"\nproject/gallery/renamed/plan \"edited\"\nproject/index \"old\"\n")
	})
}

func TestRestoreBlockedReplacement(t *testing.T) {
	on(t, "edited file moved into a replacement folder", func(t *testing.T, d *drive) {
		d.write("project/draft/intro", "first")
		seq := d.write("project/plan", "first")
		d.move("project/draft", "archive")
		d.move("project/plan", "project/DRAFT/nested/renamed")
		d.as(bob).write("project/DRAFT/nested/renamed", "edited")
		before := d.tree()
		result, err := Restore(t.Context(), d, Moment{Path: "project", AsOf: seq}, Options{})
		if err != nil || len(result.Commits)+len(result.Done) != 0 || len(result.Left) == 0 {
			t.Fatalf("unexpected restore %+v, %v", result, err)
		}
		d.want(before)
	})
}
