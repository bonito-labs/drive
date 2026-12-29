package history

import "testing"

func TestInputsAfterNameReuse(t *testing.T) {
	on(t, "reviewing an edit saved at the old name", func(t *testing.T, d *drive) {
		const old, moved = "order.txt", "print-order.txt"
		d.write(old, "400 matte")
		id := d.entry(old).ID
		d.as(robot).move(old, moved)
		d.as(bob).write(old, "400 foil")
		source := d.entry(old)

		// Ada incorporates Bob's edit, then independently updates his file
		// to the same contents. The review still cites Bob's earlier version.
		d.made(moved, "1400 foil", old)
		review := d.entry(moved)
		d.write(old, "1400 foil")
		got, err := Inputs(t.Context(), d, id, 0)
		if err != nil || got.Entry != review || got.Commit.Actor != review.Actor || !got.Changed || len(got.Inputs) != 1 {
			t.Fatalf("review of moved file: %+v, %v", got, err)
		}
		in := got.Inputs[0]
		if in.ID != source.ID || in.Rev != source.Rev || in.Path != old || in.State != Changed {
			t.Fatalf("want %s at revision %d, got %+v", source.ID, source.Rev, in)
		}
		then, err := Inputs(t.Context(), d, in.ID, in.Rev)
		if err != nil || then.Entry != source || then.Commit.Actor != source.Actor {
			t.Fatalf("original writer at the reused name: %+v, %v", then, err)
		}
	})
}
