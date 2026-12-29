package merge

import (
	"strings"
	"testing"
)

// If the labels are not in the first row, one column belongs to one side.
func TestTableHeadings(t *testing.T) {
	const (
		budget  = "Budget,,\n,,\nItem,Qty,Price (USD)\nPen,5,50\nPaper,7,70\nInk,9,90\n"
		rota    = "Shifts,,\nWeek 50,,\nName,Mon,Tue\nJo,,\nPat,,\nLee,,\n"
		log     = "time,temp,note\ns,degC,text\n0,20,a\n10,25,b\n20,31,c\n"
		regions = "North,,\nItem,Qty,USD\nPen,5,50\nInk,6,60\n,,\nSouth,,\nItem,Qty,USD\nCap,7,70\nMug,8,80\nTie,9,90\n"
		survey  = "id,q1,q2\nid,\"Age,\nin years\",\"Height,\nin cm\"\na,30,180\nb,41,175\nc,52,169\n"
		grouped = "Shopping,,\n,,\nItem,Qty,Cost\nLeek,1,2\nKale,2,3\n,,\nMilk,1,1\nBrie,1,4\n"
		orders  = budget + ",,\nSupplier,Lead days,Contact\nAcme,3,Ann\nBolt,5,Bo\nCore,7,Cy\n"
		club    = "Club,,\n,,\nName,Team,Role\nAnn,Red,Lead\nBo,Blue,Dev\nCy,Red,QA\nDi,Blue,Dev\nEd,Red,Ops\n"
		guests  = "Dinner,,\nSaturday,,\nAnn,Leeds,vegan\nBo,York,fish\nCy,Hull,fish\nDi,Bath,meat\n"
		scores  = "Name,Test,Exam\nAnn,N/A,40\nBo,50,60\nCy,60,50\nDi,70,80\n"
	)
	for _, tc := range []struct {
		name, base, before, after, edit, replacement string
		merges                                       bool
	}{
		{"currency below a title", budget, "USD", "EUR", "9,90", "9,95", false},
		{"currency and a new row", budget, "USD", "EUR", "9,90\n", "9,90\nCap,1,15\n", false},
		{"currency and another column", budget, "USD", "EUR", "9,90", "8,90", true},
		{"currency and a deleted row", budget, "USD", "EUR", "Paper,7,70\n", "", true},
		{"day below two titles", rota, "Mon", "Wed", "Lee,,", "Lee,x,", false},
		{"day and another day", rota, "Mon", "Wed", "Lee,,", "Lee,,x", true},
		{"units and a note", log, "degC", "degF", "31,c", "31,d", true},
		{"currency of a second table", regions, "USD\nCap", "EUR\nCap", "9,90", "9,95", false},
		{"currency of the other table", regions, "USD\nCap", "EUR\nCap", "5,50", "5,55", false},
		{"rows under one label with an empty row between", grouped, "Cost", "Cost (EUR)", "Brie,1,4", "Brie,1,5", false},
		{"another column of such rows", grouped, "Cost", "Cost (EUR)", "Brie,1,4", "Brie,2,4", true},
		{"quoted label and another answer", survey, "in years", "in months", "169", "170", true},
		{"currency and a table with labels of its own", orders, "USD", "EUR", "7,Cy", "7,Dee", false},
		{"currency and the total after an empty row", orders, "USD", "EUR", "9,90\n", "9,90\n,,\nTotal,,210\n", false},
		{"team under a title", club, "Team", "Backup", "Ed,Red", "Ed,Blue", false},
		{"a list without labels", guests, "Leeds", "Derby", "Bath", "Ripon", false},
		{"a new item under another word for item", budget, "Item", "Product", "9,90\n", "9,90\nCap,1,15\n", false},
		{"a missing score", scores, "N/A", "absent", "Di,70", "Di,75", true},
		{"two rows of numbers", budget, "5,50", "5,55", "9,90", "9,95", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ours := strings.Replace(tc.base, tc.before, tc.after, 1)
			v := versions{tc.base, ours, strings.Replace(tc.base, tc.edit, tc.replacement, 1)}
			want := ""
			if tc.merges {
				want = strings.Replace(ours, tc.edit, tc.replacement, 1)
			}
			if got, ok := checkMerge(t, "sheet.csv", v); ok != tc.merges || got != want {
				t.Errorf("got %q, %t, want %q", got, ok, want)
			}
		})
	}
}
