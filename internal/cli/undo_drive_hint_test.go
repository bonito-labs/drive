package cli

import (
	"strings"
	"testing"
)

// Commit numbers can refer to entirely different work on the usual drive.
func TestUndoHintNamesTheDrive(t *testing.T) {
	for _, args := range [][]string{{"--drive", "team"}, {"--in", "team:notes"}} {
		t.Run(args[0], func(t *testing.T) {
			d := twoDrives(t)
			d.at("Drive", "one", "one")
			d.at("Drive", "keep", "unrelated")
			d.at("team", "notes/a", "original")

			r := d.ok(append([]string{"undo", "1", "--yes"}, args...)...)
			_, hint, ok := strings.Cut(r.out, "To take that back: bonito ")
			if !ok {
				t.Fatalf("no command in %q", r.out)
			}
			d.ok(append(strings.Fields(hint), "--yes")...)
			d.reads("Drive", "keep", "unrelated")
			d.reads("team", "notes/a", "original")
		})
	}
}
