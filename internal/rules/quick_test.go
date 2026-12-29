package rules

import (
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// What is matched without an expression has to match the same.
func TestQuickPatternsAreGlobs(t *testing.T) {
	parts := []string{"a", "b", ".claude", "A", "ab", "x.md", "X.MD"}
	path := func(n int) string {
		var p []string
		for range n {
			p = append(p, parts[rand.IntN(len(parts))])
		}
		return strings.Join(p, "/")
	}
	quick := 0
	for range 20_000 {
		pattern := path(1)
		if rand.IntN(2) == 0 {
			pattern = "**/" + pattern + "/**"
		}
		one, err := compile(api.Rule{Where: []string{pattern}})
		if err != nil {
			t.Fatal(err)
		}
		if len(one.globs) == 0 {
			quick++
		}
		glob, err := names.Glob(names.Fold(pattern))
		if err != nil {
			t.Fatal(err)
		}
		p := names.Fold(path(1 + rand.IntN(4)))
		if got, want := one.covers(p), glob.MatchString(p); got != want {
			t.Fatalf("%s covers %s: %v, as a glob %v", pattern, p, got, want)
		}
	}
	if quick != 20_000 {
		t.Fatal(quick)
	}
}
