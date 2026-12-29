package history

import (
	"context"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type restoredDrive struct{ api.Drive }

func (d restoredDrive) Info(ctx context.Context) (api.DriveInfo, error) {
	info, err := d.Drive.Info(ctx)
	info.Epoch += "-changed"
	return info, err
}

// Restoring either version says "It gets its earlier content back." The
// question is about one version on one drive, even when the steps look alike.
func TestRestoreReviewPinsTheMomentAndDrive(t *testing.T) {
	for _, name := range []string{"another version", "after a server restore"} {
		t.Run(name, func(t *testing.T) {
			d := newDrive(t)
			first := d.write("plan", "first")
			second := d.write("plan", "second")
			last := d.write("plan", "current")
			m := Moment{Path: "plan", AsOf: first}
			preview, err := Restore(t.Context(), d, m, Options{DryRun: true, Review: new(string)})
			if err != nil || preview.Review == "" || len(preview.Done) != 1 {
				t.Fatalf("preview: %+v, %v", preview, err)
			}
			var current api.Drive = d
			if name == "another version" {
				m.AsOf = second
			} else {
				current = restoredDrive{d}
			}
			res, err := Restore(t.Context(), current, m, Options{Review: &preview.Review})
			if api.CodeOf(err) != api.CodeStale || len(res.Commits) != 0 || d.entry("plan").Rev != last {
				t.Fatalf("applied another plan: %+v, %v", res, err)
			}
		})
	}
}
