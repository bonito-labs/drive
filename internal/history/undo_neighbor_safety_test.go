package history

import (
	"fmt"
	"testing"
)

func TestUndoNeighborSafety(t *testing.T) {
	for _, c := range []struct{ name, before, selected, later string }{
		{"stay.txt", "Check in: 2027-05-20\nCheck out: 2027-05-26\n", "Check in: 2027-05-13\nCheck out: 2027-05-26\n", "Check in: 2027-05-13\nCheck out: 2027-05-17\n"},
		{"seats.md", "Seat limit: 8\nAdult tickets: 4\nChild tickets: 1\n", "Seat limit: 8\nAdult tickets: 2\nChild tickets: 1\n", "Seat limit: 8\nAdult tickets: 2\nChild tickets: 6\n"},
		{"exports.md", "- Create out/cedar.zip\n- Notify editor\n", "- Create out/maple.zip\n- Notify editor\n", "- Create out/maple.zip\n- Send maple.zip to editor\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newDrive(t)
			d.write(c.name, c.before)
			d.as(robot).write(c.name, c.selected)
			d.as(bob).write(c.name, c.later)
			result := d.undo(Selection{Session: "s1"})
			d.want(fmt.Sprintf("%s %q\n", c.name, c.later))
			if len(result.Commits) != 0 || len(result.Done) != 0 || len(result.Left) != 1 {
				t.Fatalf("%+v", result)
			}
		})
	}
	t.Run("separate entries", func(t *testing.T) {
		d := newDrive(t)
		d.write("room.txt", "Host: Lena\nProjector: Yes\nRoom: Elm\n")
		d.as(robot).write("room.txt", "Host: Tomas\nProjector: Yes\nRoom: Elm\n")
		d.as(bob).write("room.txt", "Host: Tomas\nProjector: Yes\nRoom: Fir\n")
		result := d.undo(Selection{Session: "s1"})
		d.want(fmt.Sprintf("room.txt %q\n", "Host: Lena\nProjector: Yes\nRoom: Fir\n"))
		if len(result.Commits) != 1 || len(result.Done) != 1 || len(result.Left) != 0 {
			t.Fatalf("%+v", result)
		}
	})
}
