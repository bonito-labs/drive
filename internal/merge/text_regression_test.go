package merge

import "testing"

func TestSharedCountBesideEdit(t *testing.T) {
	// Each writer counted their own addition. Together there are four names.
	for _, c := range []struct{ name, before, after string }{
		{"insert around", "Total: 2\n", "Roster\nTotal: 3\n---\n"},
		{"delete around", "Roster\nTotal: 2\n---\n", "Total: 3\n"},
		{"insert before", "Total: 2\n", "Roster\nTotal: 3\n"},
		{"insert after", "Total: 2\n", "Total: 3\nRoster\n"},
		{"delete before", "Roster\nTotal: 2\n", "Total: 3\n"},
		{"delete after", "Total: 2\nRoster\n", "Total: 3\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			both(t, "names.txt", c.before+"Alice\nBob\n", c.after+"Alice\nCarol\nBob\n", c.after+"Alice\nBob\nDave\n", "")
		})
	}

	// A shared heading change without a changed count is safe.
	both(t, "names.txt", "Guests\nAlice\nBob\n", "Roster\nGuests invited\nAlice\nCarol\nBob\n",
		"Roster\nGuests invited\nAlice\nBob\nDave\n", "Roster\nGuests invited\nAlice\nCarol\nBob\nDave\n")
}
