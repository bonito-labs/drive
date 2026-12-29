package search_test

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestLongLineShowsTheMatch(t *testing.T) {
	pad := strings.Repeat("éx ", 69)
	long := "note " + strings.Repeat("!", 280) + " due"
	for _, tc := range []struct {
		query, text, want string
	}{
		{`"billing review"`, pad + "review billing " + pad + "billing review " + pad, "billing review"},
		{`launch -"billing review"`, pad + "review billing " + pad + "launch " + pad, "launch"},
		{`draft "billing review"`, "draft " + strings.Repeat(pad, 60) + "billing review " + pad, "billing review"},
		{`"note due"`, pad + long + " " + pad, long},
	} {
		t.Run(tc.query, func(t *testing.T) {
			_, src := drive(t, "note.txt", tc.text)
			page := both(t, src)(tc.query)
			if len(page.Hits) != 1 || len(page.Hits[0].Lines) != 1 {
				t.Fatalf("expected one matching line, got %+v", page)
			}
			got := page.Hits[0].Lines[0].Text
			if !strings.Contains(got, tc.want) || len(got) > 300 || !utf8.ValidString(got) || !strings.Contains(tc.text, got) {
				t.Errorf("snippet %q should show %q", got, tc.want)
			}
		})
	}
}
