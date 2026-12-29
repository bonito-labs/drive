package search

import "testing"

func TestLongSIsAnS(t *testing.T) {
	var c cutter
	terms := func(text string) (all []uint64) {
		c.cut([]byte(text), func(w wordAt) { all = append(all, w.term) })
		return all
	}
	for _, text := range []string{"ſales", "ẛales"} {
		if got, want := terms(text), terms("sales"); len(got) != 1 || got[0] != want[0] {
			t.Errorf("%q gave %v, want %v", text, got, want)
		}
	}
}
