package merge

import (
	"cmp"
	"maps"
	"slices"
	"strings"
)

// Verbs that give one thing to one holder. Whether two people can both do
// something with one thing is not in the structure of a line, so entries with
// other verbs ("reviewed", "opened") are still put in the order of time.
var (
	holds    = strings.Fields("won wins booked books reserved reserves claimed claims rented borrowed leased secured adopted elected appointed bought purchased acquired")
	goods    = strings.Fields("bought purchased acquired") // of which there may be more, unless it is "the" one
	hands    = strings.Fields("assigned awarded allocated sold")
	releases = strings.Fields("returned returns released releases cancelled canceled cancels freed vacated")
	helpers  = strings.Fields("has have had is was were been be will now")
	joints   = strings.Fields("for at on in by from to with during until")
	fillers  = strings.Fields("the for at on in whole entire full")
	several  = strings.Fields("a an some another more")
)

// claim says that one holder has things, such as "hall" and "van".
type claim struct {
	who  string
	what []string
}

// thingsIn splits words at "and" into the things that they name.
func thingsIn(words []string) (all []string) {
	words = append(slices.Clip(words), "and")
	for from, i := 0, 0; i < len(words); i++ {
		if words[i] != "and" {
			continue
		}
		thing := slices.DeleteFunc(slices.Clone(words[from:i]), func(w string) bool { return slices.Contains(fillers, w) })
		if len(thing) > 0 && !slices.Contains(several, thing[0]) {
			all = append(all, strings.Join(thing, " "))
		}
		from = i + 1
	}
	return all
}

// starts lists the thing and what it begins with. "hall today" may be "hall".
func starts(thing string) []string {
	all := []string{thing}
	for i := 0; i < len(thing) && len(all) <= 12; i++ {
		if thing[i] == ' ' {
			all = append(all, thing[:i])
		}
	}
	return all
}

// readClaim finds "Ann booked the hall for noon", "Hall booked by Ann for
// noon", "Hall assigned to Ann" and "Bo awarded the cup to Ann".
func readClaim(all []string) (c claim, ok bool) {
	v := slices.IndexFunc(all, func(w string) bool { return slices.Contains(holds, w) || slices.Contains(hands, w) })
	if v < 1 || v+1 >= len(all) {
		return c, false
	}
	who, what := all[:v], all[v+1:]
	for len(who) > 0 && slices.Contains(helpers, who[len(who)-1]) {
		who = who[:len(who)-1]
	}
	switch {
	case what[0] == "to" || what[0] == "by":
		who, what = holder(what[1:], who)
	case slices.Contains(hands, all[v]):
		to := slices.Index(what, "to")
		if to < 0 || what[0] != "the" {
			return c, false
		}
		who, what = holder(what[to+1:], what[:to])
	case slices.Contains(joints, what[0]), slices.Contains(goods, all[v]) && what[0] != "the":
		return c, false
	}
	if len(who) == 0 || len(who) > 4 || slices.Contains(who, "not") || slices.Contains(who, "never") {
		return c, false
	}
	c = claim{strings.Join(who, " "), thingsIn(what)}
	return c, len(c.what) > 0
}

// holder takes the name from the start of rest. What follows it, such as
// "for noon", belongs to the thing.
func holder(rest, thing []string) (who, what []string) {
	n := slices.IndexFunc(rest, func(w string) bool { return slices.Contains(joints, w) })
	switch {
	case n < 0:
		return rest, thing
	case rest[n] == "by":
		return rest[:n], thing
	}
	return rest[:n], slices.Concat(thing, rest[n:])
}

// givenBack reads "Ann returned the ladder" and "Ladder returned by Ann". Only
// the thing itself counts: "cancelled the cleaning of the hall" keeps the hall.
func givenBack(all []string) (things []string) {
	v := slices.IndexFunc(all, func(w string) bool { return slices.Contains(releases, w) })
	if v < 0 {
		return nil
	}
	thing := all[v+1:]
	if len(thing) == 0 || thing[0] == "by" || thing[0] == "to" {
		thing = all[:v]
		for len(thing) > 0 && slices.Contains(helpers, thing[len(thing)-1]) {
			thing = thing[:len(thing)-1]
		}
	}
	if to := slices.IndexFunc(thing, func(w string) bool { return w == "to" || w == "by" || w == "from" }); to >= 0 {
		thing = thing[:to]
	}
	return thingsIn(thing)
}

// holding is an entry about one thing: who has it now, or nobody.
type holding struct {
	time, who string
	from      side
	back      bool
}

// rivals reports whether one writer gave a thing to someone while the other
// gave it to someone else. Both can stay if it was given back in between, or
// if the log already shows that several can hold it on one day.
func (j *job) rivals(events [3][]event) bool {
	type giving struct {
		holding
		things []string
	}
	things := map[string][]holding{}
	var by [3]map[string]bool
	var back []giving
	size := 0
	for s := range events {
		by[s] = map[string]bool{}
		for _, e := range events[s] {
			all := logWords(e.said)
			j.spend(100 * len(all))
			if c, ok := readClaim(all); ok {
				for _, key := range c.what {
					by[s][key] = true
					things[key] = append(things[key], holding{e.time, c.who, side(s), false})
				}
			}
			if given := givenBack(all); given != nil {
				back = append(back, giving{holding{e.time, "", side(s), true}, given})
				size += len(given)
			}
		}
	}
	// Two writers may name one thing with more or fewer words.
	clash := func(short, long string) bool {
		all := things[long]
		if short != long {
			all = slices.Concat(things[short], all)
		}
		j.spend(10*size*len(long) + 100*len(all))
		for _, g := range back {
			if slices.Contains(g.things, short) || slices.Contains(g.things, long) {
				all = append(all, g.holding)
			}
		}
		// In one second a thing is given back before someone else gets it.
		slices.SortFunc(all, func(x, y holding) int {
			return cmp.Or(strings.Compare(x.time, y.time), strings.Compare(x.who, y.who))
		})
		return clashing(all)
	}
	for s := inOurs; s <= inTheirs; s++ {
		other := by[inOurs+inTheirs-s]
		for _, long := range slices.Sorted(maps.Keys(by[s])) {
			j.spend(12 * len(long))
			for _, short := range starts(long) {
				if other[short] && (short != long || s == inOurs) && clash(short, long) {
					return true
				}
			}
		}
	}
	return false
}

// clashing reads the entries about one thing in the order of time.
func clashing(all []holding) (clash bool) {
	var last holding
	var seen [3]holding // the last one that each writer saw
	for _, h := range all {
		if h.back {
			last, seen = holding{}, [3]holding{}
			continue
		}
		for s := inOurs; s <= inTheirs; s++ {
			if h.from != inBase && h.from != s {
				continue
			}
			if was := seen[s]; was.who != "" && was.who != h.who && was.time[:10] == h.time[:10] {
				return false
			}
			seen[s] = h
		}
		if h.from == inBase {
			continue
		}
		if last.who != "" && last.who != h.who && last.from != h.from {
			clash = true
		}
		last = h
	}
	return clash
}
