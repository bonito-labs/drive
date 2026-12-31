package merge

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestOneThingForTwo(t *testing.T) {
	const start = "2026-11-02 08:00:00 Desk opened\n"
	at := func(minute, said string) string { return "2026-11-02 09:" + minute + ":00 " + said + "\n" }
	for _, c := range []struct {
		what, base, ours, theirs string
		merge                    bool
	}{
		{"one prize", "", at("01", "Iris won the apron"), at("02", "Jo won the apron"), false},
		{"two prizes", "", at("01", "Iris won the apron"), at("02", "Jo won the mug"), true},
		{"one role", "", at("01", "Closing shift assigned to Paz"), at("02", "Closing shift assigned to Noor"), false},
		{"two roles", "", at("01", "Closing shift assigned to Paz"), at("02", "Opening shift assigned to Noor"), true},
		{"one slot", "", at("01", "Mina booked Cedar for noon"), at("02", "Cedar booked by Eli for noon"), false},
		{"two slots", "", at("01", "Mina booked Cedar for noon"), at("02", "Eli booked Cedar for dusk"), true},
		{"other words", "", at("01", "Judges awarded the silver cup to Ada"), at("02", "Bo has won the silver cup"), false},
		{"the same holder", "", at("01", "Mina booked Cedar for noon"), at("02", "Cedar booked by Mina for noon"), true},
		{"what many can do", "", at("01", "Iris pulled the mail"), at("02", "Jo pulled the mail"), true},
		{"one of many", "", at("01", "Iris won a mug"), at("02", "Jo won a mug"), true},
		{"not booked", "", at("01", "Mina has not booked Cedar"), at("02", "Eli booked Cedar"), true},
		{"given back", "", at("01", "Mina borrowed the ladder") + at("03", "Ladder returned"), at("05", "Eli borrowed the ladder"), true},
		{"given back too late", "", at("01", "Mina borrowed the ladder") + at("07", "Ladder returned"), at("05", "Eli borrowed the ladder"), false},
		{"something else given back", "", at("01", "Mina borrowed the ladder") + at("03", "Drill returned"), at("05", "Eli borrowed the ladder"), false},
		{"shared before", at("01", "Lee booked the tour") + at("02", "Kim booked the tour"), at("04", "Mina booked the tour"), at("05", "Eli booked the tour"), true},
		{"taken before", at("01", "Lee booked the tour"), at("04", "Mina booked the van"), at("05", "Eli booked the van"), false},
		{"handed on before", "", at("01", "Ann booked the hall") + at("02", "Ann released the hall") + at("03", "Carol booked the hall"), at("04", "Bob booked the hall"), false},
		{"other thing given back in one entry", "", at("01", "Ann booked the east hall"), at("02", "Bob booked the east hall and released the west hall"), false},
		{"looked at", "", at("01", "Ann booked the east hall"), at("02", "Bob inspected the east hall"), true},
		{"goods", "", at("01", "Ann bought coffee"), at("02", "Bob bought coffee"), true},
		{"one good", "", at("01", "Ann bought the piano"), at("02", "Bob bought the piano"), false},
		{"denied", "", at("01", "Ann booked the east hall"), at("02", "Bob never booked the east hall"), true},
	} {
		t.Run(c.what, func(t *testing.T) {
			want := ""
			if c.merge {
				want = start + c.base + c.ours + c.theirs
			}
			both(t, "desk.log", start+c.base, start+c.base+c.ours, start+c.base+c.theirs, want)
		})
	}
}

// Neither the order of the writers nor the number of entries may decide.
func TestManyClaims(t *testing.T) {
	const start = "2026-11-02 08:00:00 Desk opened\n"
	at := func(second int, said string) string { return fmt.Sprintf("2026-11-02 09:00:%02d %s\n", second, said) }
	var east, west, words strings.Builder
	for i := range 2600 {
		room := strings.Repeat(string(rune('a'+i%26)), 1+i/26)
		east.WriteString(at(1, "Alice booked room east "+room))
		west.WriteString(at(2, "Bob booked room west "+room))
	}
	both(t, "a.log", start, start+east.String(), start+west.String(), start+east.String()+west.String())

	long := at(3, strings.Repeat("note ", 5000)) + strings.Repeat(at(4, "Bob booked the hall"), 800)
	first := at(1, "Ann booked the hall") + at(2, "Ann released the hall")
	both(t, "a.log", start, start+first, start+long, start+first+long)

	words.WriteString(strings.Repeat("x ", 30000))
	v := versions{start, start + at(1, "Ann booked "+words.String()+"z"), start + at(2, strings.Repeat("y ", 30000)+"x")}
	checkWork(t, "a.log", v, 5*time.Second)
	ann, bob := strings.Repeat(at(2, "Ann booked the hall"), 100), strings.Repeat(at(3, "Bob booked the hall"), 100)
	checkWork(t, "a.log", versions{start, start + at(2, "Ann released the hall") + ann, start + bob}, 5*time.Second)
}

func TestLogClaimsDoNotGuess(t *testing.T) {
	const start = "2026-11-02 08:00:00 Desk opened\n"
	at := func(minute, said string) string { return "2026-11-02 09:" + minute + ":00 " + said + "\n" }
	for _, c := range []struct{ what, ours, theirs string }{
		{"second of two things", at("01", "Ann booked the hall and the van"), at("02", "Bo booked the van")},
		{"one says when", at("01", "Ann booked the hall today"), at("02", "Bo booked the hall")},
		{"the other says when", at("01", "Ann booked the hall"), at("02", "Bo booked the hall today")},
		{"something about the thing cancelled", at("01", "Ann booked the hall") + at("02", "Ann cancelled the cleaning of the hall"), at("03", "Bo booked the hall")},
	} {
		t.Run(c.what, func(t *testing.T) {
			both(t, "desk.log", start, start+c.ours, start+c.theirs, "")
		})
	}
	for _, c := range []struct{ what, ours, theirs string }{
		{"two given back", at("01", "Ann borrowed the ladder") + at("02", "Ann returned the drill and the ladder"), at("03", "Bo borrowed the ladder")},
		{"given back to a place", at("01", "Ann borrowed the ladder") + at("02", "Ann returned the ladder to the shed"), at("03", "Bo borrowed the ladder")},
	} {
		t.Run(c.what, func(t *testing.T) {
			both(t, "desk.log", start, start+c.ours, start+c.theirs, start+c.ours+c.theirs)
		})
	}
}
