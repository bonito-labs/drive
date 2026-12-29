package merge

import (
	"strings"
	"testing"
)

func TestTableColumns(t *testing.T) {
	const shifts = "Shifts||\n"
	const days = "Name|Mon|Tue\n"
	const swappedDays = "Name|Tue|Mon\n"
	const rows = "Jo||\nLee||\n"
	const monday = "Jo||\nLee|x|\n"

	for _, tc := range []struct{ name, base, a, b, want string }{
		{
			"days below a title",
			shifts + days + rows,
			shifts + swappedDays + rows,
			shifts + days + monday,
			"",
		},
		{
			"quoted labels across a fixed column",
			"Shifts|||\nName|\"Mon, AM\"|Notes|\"Tue, AM\"\nJo|||\nLee|||\n",
			"Shifts|||\nName|\"Tue, AM\"|Notes|\"Mon, AM\"\nJo|||\nLee|||\n",
			"Shifts|||\nName|\"Mon, AM\"|Notes|\"Tue, AM\"\nJo|||\nLee|x||\n",
			"",
		},
		{
			"independent shifts under unchanged days",
			shifts + days + "Jo||\nPat||\nLee||\n",
			shifts + days + "Jo||x\nPat||\nLee||\n",
			shifts + days + "Jo||\nPat||\nLee|x|\n",
			shifts + days + "Jo||x\nPat||\nLee|x|\n",
		},
	} {
		for _, format := range []struct{ file, sep string }{{"shifts.csv", ","}, {"shifts.tsv", "\t"}} {
			t.Run(format.file+"/"+tc.name, func(t *testing.T) {
				table := func(s string) string { return strings.ReplaceAll(s, "|", format.sep) }
				base, want := []byte(table(tc.base)), table(tc.want)
				for _, pair := range [][2]string{{tc.a, tc.b}, {tc.b, tc.a}} {
					a, b := []byte(table(pair[0])), []byte(table(pair[1]))
					got, ok := Merge(format.file, base, a, b)
					if !ok && Why(format.file, base, a, b) == broken {
						t.Errorf("merge panicked for %q and %q", a, b)
					} else if ok != (want != "") || string(got) != want {
						t.Errorf("first %q, second %q: got %q, %t, want %q, %t", a, b, got, ok, want, want != "")
					}
				}
			})
		}
	}
}

func TestUnevenTableSameID(t *testing.T) {
	const base = "id,name\n1,ann\n2,bo\nnotes\n"
	const ours, theirs = "id,name\n5,cy\n1,ann\n2,bo\nnotes\n", "id,name\n1,ann\n2,bo\nnotes\n5,di\n"
	both(t, "x.csv", base, ours, theirs, "")
	both(t, "x.csv", base, ours, base+"6,di\n", ours+"6,di\n")
}

func TestPaddedIDColumn(t *testing.T) {
	for _, head := range []string{"item,id\n", "item, id \n", "item,\" ID \"\n"} {
		for _, tail := range []string{"", "notes\n"} {
			base := head + "ann,1\nbo,2\n" + tail
			ours := head + "cy,5\nann,1\nbo,2\n" + tail
			both(t, "products.csv", base, ours, base+"di,5\n", "")
			both(t, "products.csv", base, ours, base+"di,6\n", ours+"di,6\n")
		}
	}
}
