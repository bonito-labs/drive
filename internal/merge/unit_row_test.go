package merge

import (
	"strings"
	"testing"
)

func TestUnitRow(t *testing.T) {
	const head = "site,depth,weight\n"
	const units = "\" Units \",cm,kg\n"
	const rows = "A,7,11\nB,8,20\nC,9,\n\n"
	const base = head + units + rows
	const changed = head + "\" Units \",cm,lb\n" + rows

	for _, tc := range []struct{ name, a, b, want string }{
		{"new value", changed, base + "D,,30\n", ""},
		{"blank row", changed, strings.TrimSuffix(base, "\n") + "D,,15\n", ""},
		{"filled cell", changed, strings.Replace(base, "C,9,", "C,9,23", 1), ""},
		{"empty cell", changed, base + "D,,\n", changed + "D,,\n"},
		{"different column", changed, strings.Replace(base, "C,9,", "C,10,", 1), strings.Replace(changed, "C,9,", "C,10,", 1)},
		{"cleared unit", head + "unit,cm,\n" + rows, base + "D,,30\n", ""},
		{"deleted row", changed, strings.TrimSuffix(base, "C,9,\n\n"), strings.TrimSuffix(changed, "C,9,\n\n")},
		{"same units", changed + "D,,37\n", strings.Replace(changed, "B,8,20", "B,8,21", 1), strings.Replace(changed, "B,8,20", "B,8,21", 1) + "D,,37\n"},
	} {
		for _, file := range []string{"survey.csv", "survey.tsv"} {
			t.Run(file+"/"+tc.name, func(t *testing.T) {
				v, want := versions{base, tc.a, tc.b}, tc.want
				if strings.HasSuffix(file, ".tsv") {
					for i := range v {
						v[i] = strings.ReplaceAll(v[i], ",", "\t")
					}
					want = strings.ReplaceAll(want, ",", "\t")
				}
				if got, ok := checkMerge(t, file, v); ok != (want != "") || got != want {
					t.Fatalf("got %q, %t, want %q", got, ok, want)
				}
				if why := checkWhy(t, file, v); why == tooLarge {
					t.Fatal(why)
				}
			})
		}
	}
}
