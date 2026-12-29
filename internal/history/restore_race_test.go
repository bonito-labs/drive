package history

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// What someone does while a restore runs must not be taken back without a word.
func TestRestoreNoticesAChange(t *testing.T) {
	for _, c := range []struct {
		name      string
		before    func(d *drive)
		meanwhile func(d *drive)
		want      string
	}{
		{"the file is deleted", nil, func(d *drive) { d.remove("a/b/p") }, "a/\na/b/\n"},
		{"the file is edited", nil, func(d *drive) { d.write("a/b/p", "theirs") }, "a/\na/b/\na/b/p \"theirs\"\n"},
		{"the folder above is deleted", nil, func(d *drive) { d.remove("a") }, ""},
		{"it is brought back and edited", func(d *drive) { d.remove("a/b/p") }, func(d *drive) {
			page, err := d.List(d.Context(), api.ListOptions{Deleted: true})
			if err != nil {
				d.Fatal(err)
			}
			d.back(page.Entries[0].ID)
			d.write("a/b/p", "theirs")
		}, "a/\na/b/\na/b/p \"theirs\"\n"},
	} {
		on(t, c.name, func(t *testing.T, d *drive) {
			first := d.write("a/b/p", "old")
			d.write("a/b/p", "new")
			rev := first
			if c.before != nil {
				c.before(d)
			}
			late := &meanwhile{Drive: d.Drive, do: func() { c.meanwhile(d) }}
			result, err := Restore(t.Context(), late, Moment{Path: "a/b/p", Rev: rev}, Options{})
			if err == nil {
				t.Errorf("it said %v, left %v", result.Done, result.Left)
			}
			d.want(c.want)
		})
	}
}
