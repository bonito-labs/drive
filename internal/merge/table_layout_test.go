package merge

import (
	"strings"
	"testing"
)

func TestTableLayout(t *testing.T) {
	for _, tc := range []struct{ name, base, before, after, edit, replacement, want string }{
		{"repeated group labels", "id,Day,Day\nName,Mon,Tue\nJo,,\nLee,,\n", "Mon,Tue", "Tue,Mon", "Lee,,", "Lee,x,", ""},
		{"inserted labels", "Shifts,,\nJo,,\nLee,,\n", "Shifts,,", "Shifts,,\nName,Tue,Mon", "Lee,,", "Lee,x,", ""},
		{"renamed day", "Shifts,,\nName,Mon,Tue\nJo,,\nLee,,\n", "Mon,Tue", "Wed,Tue", "Lee,,", "Lee,x,", ""},
		{"key in the second column", "Name,id\nAnn,2026-12-01\nBo,2026-12-02\nLee,2026-12-03\n", "12-01", "12-08", "12-03", "12-08", ""},
		{"different dates", "Name,id\nAnn,2026-12-01\nBo,2026-12-02\nLee,2026-12-03\n", "12-01", "12-08", "12-03", "12-09",
			"Name,id\nAnn,2026-12-08\nBo,2026-12-02\nLee,2026-12-09\n"},
		{"switch two assignments in one row", "id,Mon,Tue\na,Ann,Bo\nb,,\nc,,\n", "Ann,Bo", "Bo,Ann", "c,,", "c,Lee,",
			"id,Mon,Tue\na,Bo,Ann\nb,,\nc,Lee,\n"},
		{"independent edits after an empty assignment", "id,Mon,Tue\na,,\nb,Ann,Bo\nc,,\nd,,\n", "Ann,Bo", "Bo,Ann", "d,,", "d,Lee,",
			"id,Mon,Tue\na,,\nb,Bo,Ann\nc,,\nd,Lee,\n"},
		{"repeated team", "team_id,name,role\na,A,copy\nb,B,compare\na,C,drive\n", "A,copy", "A,review", "C,drive", "C,query",
			"team_id,name,role\na,A,review\nb,B,compare\na,C,query\n"},
		{"index without a name", ",Mon,Tue\nA,Ann,Bo\nB,Kim,Jo\nC,Lee,Tom\n", "Ann", "May", "Lee", "Tim",
			",Mon,Tue\nA,May,Bo\nB,Kim,Jo\nC,Tim,Tom\n"},
		{"move one shift", "Shifts,,\nName,Mon,Tue\nJo,,\nPat,x,\nKim,,\nLee,,\n", "Pat,x,", "Pat,,x", "Lee,,", "Lee,x,",
			"Shifts,,\nName,Mon,Tue\nJo,,\nPat,,x\nKim,,\nLee,x,\n"},
		{"names in one column", "Name\nJo\nPat\nLee\n", "Jo", "Jane", "Lee", "Li", "Name\nJane\nPat\nLi\n"},
	} {
		for _, file := range []string{"sheet.csv", "sheet.tsv"} {
			t.Run(file+"/"+tc.name, func(t *testing.T) {
				v := versions{tc.base, strings.Replace(tc.base, tc.before, tc.after, 1), strings.Replace(tc.base, tc.edit, tc.replacement, 1)}
				want := tc.want
				if strings.HasSuffix(file, ".tsv") {
					for i := range v {
						v[i] = strings.ReplaceAll(v[i], ",", "\t")
					}
					want = strings.ReplaceAll(want, ",", "\t")
				}
				if got, ok := checkMerge(t, file, v); ok != (want != "") || got != want {
					t.Errorf("got %q, %t, want %q", got, ok, want)
				}
			})
		}
	}
}
