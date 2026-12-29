package history

import "testing"

func TestRestoreRevisionAfterMoveAndDelete(t *testing.T) {
	const old, moved = "draft.md", "docs/plan.md"
	for _, c := range []struct {
		name, reused, want string
	}{
		{"old name free", "", "docs/\ndocs/plan.md \"first\"\n"},
		{"old name reused", old, "docs/\ndocs/plan.md \"first\"\ndraft.md \"other\"\n"},
		{"last name reused", moved, "docs/\ndocs/plan.md \"other\"\n"},
	} {
		on(t, c.name, func(t *testing.T, d *drive) {
			first := d.write(old, "first")
			id := d.entry(old).ID
			d.move(old, moved)
			d.write(moved, "edited")
			d.remove(moved)
			m := Moment{Path: moved, Rev: first}
			var other string
			if c.reused != "" {
				d.write(c.reused, "other")
				other = d.entry(c.reused).ID
			}
			if c.reused == moved {
				m.ID = id // choose the deleted file, but leave the new one alone
			}
			before := d.tree()
			for _, dry := range []bool{true, false} {
				r, err := Restore(t.Context(), d, m, Options{DryRun: dry})
				if err != nil {
					t.Fatal(err)
				}
				if c.reused == moved {
					if len(r.Commits) != 0 || len(r.Done) != 0 || steps(r.Left) != "left "+moved {
						t.Errorf("dry %v: expected a refusal at %s, got %+v", dry, moved, r)
					}
				} else if len(r.Left) != 0 || steps(r.Done) != "restored "+moved || r.Done[0].ID != id {
					t.Errorf("dry %v: expected %s at %s, got %+v", dry, id, moved, r)
				}
				if dry {
					d.want(before)
				}
			}
			d.want(c.want)
			if c.reused != moved && d.entry(moved).ID != id {
				t.Fatal("restored a different file")
			}
			if c.reused != "" && d.entry(c.reused).ID != other {
				t.Fatal("replaced the other file")
			}
		})
	}
}
