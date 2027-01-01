package search

import (
	"strings"
	"testing"
)

func TestJoinedNumberSeparators(t *testing.T) {
	var c cutter
	for _, text := range []string{"3.14", "31.4", "3.14.2", "12-34_56"} {
		var got []wordAt
		c.cut([]byte(text), func(w wordAt) {
			if w.kind == joined {
				got = append(got, w)
			}
		})
		want := wordAt{hashWord([]byte(text)), 0, len(text), 0, joined}
		if len(got) != 1 || got[0] != want {
			t.Errorf("%q gave %v, want %v", text, got, want)
		}
	}
}

func TestWordPrefixLimit(t *testing.T) {
	var c cutter
	prefix := strings.Repeat("a", maxWord-1)
	for _, tc := range []struct {
		text, want string
		kind       wordKind
	}{
		{prefix + "_bc_d", prefix + "b", joined},
		{prefix + "\u00df", prefix + "s", part},
		{strings.Repeat("1", maxWord) + ".2.3", strings.Repeat("1", maxWord), joined},
	} {
		var got []uint64
		c.cut([]byte(tc.text), func(w wordAt) {
			if w.kind == tc.kind {
				got = append(got, w.term)
			}
		})
		if want := hashWord(stem([]byte(tc.want))); len(got) != 1 || got[0] != want {
			t.Errorf("%q gave %v, want %v", tc.text, got, want)
		}
	}
}
