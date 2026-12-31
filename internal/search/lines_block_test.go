package search

import (
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func shownLines(t *testing.T, query, text string) (numbers []int) {
	t.Helper()
	q, err := parse(query)
	if err != nil {
		t.Fatal(err)
	}
	weight := make([]float64, q.width())
	for i := range weight {
		weight[i] = 1
	}
	for _, l := range q.lines([]byte(text), nil, weight) {
		numbers = append(numbers, l.Line)
	}
	return numbers
}

// Folding a ligature allocates, so the allocations count the text that is read.
func TestLinesLeavesTheRestOfALongText(t *testing.T) {
	for _, query := range []string{"alpha", "alpha beta", `"alpha beta"`, "\u4f1a\u8bae alpha"} {
		head := strings.Repeat("alpha beta \u4f1a\u8bae\n", api.MaxHitLines)
		read := func(tail int) float64 {
			text := head + strings.Repeat("\ufb01ne\n", tail)
			return testing.AllocsPerRun(1, func() { shownLines(t, query, text) })
		}
		some, more := read(4*lineBlock/6), read(16*lineBlock/6)
		if more > some+100 {
			t.Errorf("%s: %v allocations, and %v in a text four times as long", query, some, more)
		}
	}
}

func TestLinesFarApart(t *testing.T) {
	far := strings.Repeat("filler\n", lineBlock) // several blocks
	n := lineBlock
	some := strings.Repeat("alpha\n", 20)
	for _, c := range []struct {
		name, query, text string
		want              []int
	}{
		{"only at the end", "alpha", far + "alpha\n", []int{n + 1}},
		{"no newline at the end", "alpha", far + "alpha", []int{n + 1}},
		{"a better line at the end", "alpha beta", some + far + "beta alpha\n", []int{1, 2, 3, 4, n + 21}},
		{"another word at the end", "alpha beta", some + far + "beta\n", []int{1, 2, 3, 4, n + 21}},
		{"a phrase at the end", `"alpha beta"`, some + "beta\n" + far + "alpha beta\n", []int{20, 21, n + 22}},
		{"a joined name at the end", "alpha_beta", "alpha beta\n" + far + "alpha_beta\n", []int{1, n + 2}},
		{"other scripts at the end", "\u4f1a\u8bae cafe", "\u4f1a\u8bae\n" + far + "caf\u00e9 \u4f1a\u8bae\n", []int{1, n + 2}},
		{"one long line", "alpha", strings.Repeat("filler ", lineBlock) + "alpha\nalpha\n", []int{1, 2}},
	} {
		if got := shownLines(t, c.query, c.text); !slices.Equal(got, c.want) {
			t.Errorf("%s: lines %v, want %v", c.name, got, c.want)
		}
	}
}

func TestLinesPhraseAcrossBlocks(t *testing.T) {
	// The words of the phrase stand on both sides of where the first block ends.
	pad := strings.Repeat("x", lineBlock-1)
	text := pad + " alpha\n" + "beta\ngamma\n" + strings.Repeat("filler\n", lineBlock)
	if got := shownLines(t, `"alpha beta gamma"`, text); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("lines %v", got)
	}
}
