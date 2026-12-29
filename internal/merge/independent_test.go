package merge

import (
	"slices"
	"testing"
)

func TestCommonOrder(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want []int // nil means that the full alignment is needed
	}{
		{"axabz", "yaaqb", []int{1, -1, 2, 4, -1}},
		{"ab", "xaby", []int{1, 2}},
		{"ab", "xy", []int{-1, -1}},
		{"ab", "ba", nil},
		{"aab", "ab", nil},
		{"ab", "abb", nil},
	} {
		a, b := []rune(c.a), []rune(c.b)
		often := map[int32][2]int32{}
		(&job{left: maxWork}).anchors(a, b, often)
		got := make([]int, len(a))
		ok := commonOrder(a, b, often, got)
		if ok != (c.want != nil) || ok && !slices.Equal(got, c.want) {
			t.Errorf("%q to %q: got %v, %v, want %v", c.a, c.b, got, ok, c.want)
		}
	}
}

func TestPaddedIDs(t *testing.T) {
	for _, c := range []struct{ id, want string }{
		{"#0100", "#100"},
		{"AB_000", "ab_"},
		{"Åb-0\u200b07", "åb-7"},
		{"ABC-100", "abc-100"},
		{"ABCDE000000000000000001", "abcde1"},
		{"ABCDE0000000000000000001", "abcde0000000000000000001"},
		{"ABCDEF-01", "abcdef-01"},
		{"v01.02", "v01.02"},
	} {
		if got := same(c.id); got != c.want {
			t.Errorf("same(%q) = %q, want %q", c.id, got, c.want)
		}
	}
}
