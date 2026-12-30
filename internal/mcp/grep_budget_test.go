package mcp

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
)

func TestGrepTextBudget(t *testing.T) {
	for _, context := range []int{0, api.MaxContext} {
		t.Run(fmt.Sprintf("context_%d", context), func(t *testing.T) {
			d, a := pair(t)
			padding := strings.Repeat("界", maxLine)
			around := strings.Repeat(padding+"\n", context)
			n := 2*maxText/maxLine + 1
			if context > 0 {
				n = 3
			}
			var file strings.Builder
			for i := range n {
				fmt.Fprintf(&file, "%shit %d %s\n%s", around, i, padding, around)
			}
			put(t, d, "長.txt", file.String())
			args := in{"pattern": "hit", "context": context}
			next := regexp.MustCompile(`with cursor ([A-Za-z0-9_-]+),`)
			hits := regexp.MustCompile(`(?m)^\d+:\thit \d+ `)
			seen := 0
			for {
				got := a.ok("grep", args)
				if len(got) > maxText || !utf8.ValidString(got) || strings.ContainsRune(got, utf8.RuneError) {
					t.Fatalf("grep returned %d bytes, valid UTF-8 %t, replacement rune %t", len(got), utf8.ValidString(got), strings.ContainsRune(got, utf8.RuneError))
				}
				page := hits.FindAllString(got, -1)
				if len(page) == 0 {
					t.Fatalf("no matches after %d hits", seen)
				}
				want(t, strings.Contains(got, "context was omitted"), context > 0)
				for _, hit := range page {
					line := seen*(2*context+1) + context + 1
					want(t, hit, fmt.Sprintf("%d:\thit %d ", line, seen))
					if context > 0 {
						for _, near := range []int{line - 1, line + 1} {
							if !strings.Contains(got, fmt.Sprintf("\n%d-\t界", near)) {
								t.Fatalf("missing context line %d for match on line %d", near, line)
							}
						}
					}
					seen++
				}
				cursor := next.FindStringSubmatch(got)
				if cursor == nil {
					break
				}
				args["cursor"] = cursor[1]
			}
			want(t, seen, n)
		})
	}
}

func TestGrepLongLineKeepsTrailingMatch(t *testing.T) {
	d, a := pair(t)
	// One line fits the drive's preview and the other is already excerpted.
	first := "hitX " + strings.Repeat("界", maxLine/2) + " HIT.*"
	last := strings.Repeat("界", api.MaxLine) + " HIT.*"
	put(t, d, "long.txt", first+"\n"+last)
	got := a.ok("grep", in{"pattern": "hit.*", "literal": true, "ignore_case": true}, "2 matches")
	want(t, strings.Count(got, "HIT.*"), 2)
	want(t, strings.ContainsRune(got, utf8.RuneError), false)
}

func TestGrepOverlappingContext(t *testing.T) {
	d, a := pair(t)
	for _, file := range []string{"a.txt", "b.txt"} {
		put(t, d, file, "before\nhit\nbetween\nhit\nhit\nafter\n")
	}
	got := a.ok("grep", in{"pattern": "hit", "context": 2}, "6 matches in 2 files.")
	want(t, strings.Count(got, "1-\tbefore\n2:\thit\n3-\tbetween\n4:\thit\n5:\thit\n6-\tafter"), 2)
	want(t, strings.Count(got, "\thit"), 6)
}
