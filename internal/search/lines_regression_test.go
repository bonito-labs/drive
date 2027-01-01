package search

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/doctext"
)

func TestWindowIgnoresClippedWord(t *testing.T) {
	q, err := parse("alpha beta")
	if err != nil {
		t.Fatal(err)
	}
	line := "alpha" + strings.Repeat(" ", (16<<10)-len("alpha beta alpha")) + " beta alphax"
	_, _, match := window([]byte(line), lineMark{}, q.marks(), q)
	if match != 0 {
		t.Fatalf("selected clipped match at %d", match)
	}
}

func TestLinesWindowOffsets(t *testing.T) {
	prefix := "intro\r\n"
	for _, tc := range []struct {
		name, query, before, match string
	}{
		{"suffix at scan boundary", "alpha", "xalpha" + strings.Repeat(" ", maxShown-5), "alpha"},
		{"joined suffix", "alpha alphabeta gamma", "x_alpha_beta " + strings.Repeat(" ", maxShown), "gamma alpha"},
		{"later cluster", "alpha beta", "alpha " + strings.Repeat("\u00e9 ", maxShown), "beta alpha"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, err := parse(tc.query)
			if err != nil {
				t.Fatal(err)
			}
			text := prefix + tc.before + tc.match + strings.Repeat(" ", maxShown) + "\r\n"
			places := []doctext.Place{{At: len(prefix), Name: "A1"}, {At: len(prefix + tc.before), Name: "B1"}}
			got := q.lines([]byte(text), places, make([]float64, q.width()))
			if len(got) != 1 || got[0].Line != 2 || !strings.Contains(" "+got[0].Text+" ", " "+tc.match+" ") || got[0].Place != "B1" {
				t.Fatalf("want %q at B1 on line 2, got %+v", tc.match, got)
			}
		})
	}
}
