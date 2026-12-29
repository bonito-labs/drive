package mcp

import (
	"strings"
	"testing"
)

func TestFinalNewlineInHistoryAndReadSince(t *testing.T) {
	const mark = `\ No newline at end of file`
	for _, tc := range []struct {
		name, before, after, lines string
	}{
		{"added", "x", "x\n", "1 was\tx\n" + mark + "\n1 now\tx"},
		{"removed", "x\n", "x", "1 was\tx\n1 now\tx\n" + mark},
		{"ordinary", "x\n", "y\n", "1 was\tx\n1 now\ty"},
		{"both open", "x", "y", "1 was\tx\n" + mark + "\n1 now\ty\n" + mark},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, a := pair(t)
			const path = "results.csv"
			before := put(t, d, path, tc.before)
			after := put(t, d, path, tc.after)
			summary := "    " + strings.ReplaceAll(tc.lines, "\n", "\n    ")
			h := a.ok("history", in{"path": path, "limit": 1}, summary)
			r := a.ok("read", in{"path": path, "since": before.Rev}, tc.lines)
			put(t, d, path, "later\n")
			past := a.ok("read", in{"path": path, "since": before.Rev, "rev": after.Rev}, "rev 2,", "Since rev 1 ", tc.lines)
			want(t, strings.Count(past, mark), strings.Count(tc.lines, mark))
			want(t, strings.Count(h, mark), strings.Count(tc.lines, mark))
			want(t, strings.Count(r, mark), strings.Count(tc.lines, mark))
		})
	}
}
