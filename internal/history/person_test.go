package history

import (
	"context"
	"fmt"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type countedPages struct {
	api.Drive
	pages, changes int
}

func (d *countedPages) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	page, err := d.Drive.History(ctx, opt)
	d.pages, d.changes = d.pages+1, d.changes+len(page.Changes)
	return page, err
}

// Finding out who a name means takes one small answer however long the history is.
func TestPersonNeedsNotTheWholeHistory(t *testing.T) {
	d := realDrives(t)(t)
	d.as(bob).write("bob.md", "x")
	for i := range 3 {
		var ops []api.Op
		for j := range api.MaxPage {
			ops = append(ops, api.Op{Kind: api.OpMkdir, Path: fmt.Sprintf("%d-%d", i, j)})
		}
		d.as(robot).commit(ops...)
	}
	for text, want := range map[string][2]string{"claude": {d.entry("0-0").Actor.User, robot.Label}, "bob": {d.entry("bob.md").Actor.User, ""}} {
		counted := &countedPages{Drive: d}
		user, label, err := Person(t.Context(), counted, text, nil)
		if err != nil || user != want[0] || label != want[1] {
			t.Errorf("%s: %q, %q, %v, want %q", text, user, label, err, want)
		}
		if counted.pages != 1 || counted.changes != 0 {
			t.Errorf("%s took %d pages with %d changes, want one page of writers", text, counted.pages, counted.changes)
		}
	}
}
