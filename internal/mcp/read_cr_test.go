package mcp

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/history"
)

func TestReadSinceCarriageReturns(t *testing.T) {
	const open = "\\ No newline at end of file"
	for _, tc := range []struct{ name, before, after, lines string }{
		{"CRLF to LF", "A\r\n", "A\n", "1 was\tA\n\\ CRLF\n1 now\tA"},
		{"LF to CRLF", "A\n", "A\r\n", "1 was\tA\n1 now\tA\n\\ CRLF"},
		{"final CR removed", "A\r", "A", "1 was\tA\n\\ Final CR\n" + open + "\n1 now\tA\n" + open},
		{"only LF removed", "A\r\n", "A\r", "1 was\tA\n\\ CRLF\n1 now\tA\n\\ Final CR\n" + open},
		{"embedded CR", "A\rB\n", "A�B\n", "1 was\tA�B\n\\ CR at byte offset 1\n1 now\tA�B"},
		{"CR moved", "é\r�Z\n", "é�\rZ\n", "1 was\té��Z\n\\ CR at byte offset 2\n1 now\té��Z\n\\ CR at byte offset 5"},
		{"embedded and final CR", "é\r�\n", "é�\r\r\n", "1 was\té��\n\\ CR at byte offset 2\n1 now\té��\n\\ CR at byte offset 5\n\\ CRLF"},
		{"literal marker", "\\ CRLF\n", "A\r\n", "1 was\t\\ CRLF\n1 now\tA\n\\ CRLF"},
		{"no CR", "A\n", "B\n", "1 was\tA\n1 now\tB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, a := pair(t)
			const path = "results.csv"
			before := put(t, d, path, tc.before)
			after := put(t, d, path, tc.after)
			current := a.ok("read", in{"path": path, "since": before.Rev}, tc.lines)
			want(t, strings.HasSuffix(current, tc.lines), true)
			put(t, d, path, "later\n")
			past := a.ok("read", in{"path": path, "since": before.Rev, "rev": after.Rev}, "rev 2,", "Since rev 1 ", tc.lines)
			want(t, strings.HasSuffix(past, tc.lines), true)
		})
	}
}

func TestReadSinceCRLimitsAndOtherCallers(t *testing.T) {
	const crlf = "\\ CRLF\n"
	f := history.Against("a", []byte("keep\r\nA\r\n"), []byte("keep\r\nA\n"))
	lines, whole := formatDiffLines(f, 2, true, true)
	want(t, whole, false)
	want(t, lines, "1\tkeep\n"+crlf+"2 was\tA\n"+crlf+"(cut here; read the file for the rest)")
	plain, _ := hunks(f, 3)
	want(t, plain, "1\tkeep\n2 was\tA\n2 now\tA")
	plain, _ = changedOnly(f)
	want(t, plain, "2 was\tA\n2 now\tA")
	want(t, short(f, 2), "    2 was\tA\n    2 now\tA\n")

	d, a := pair(t)
	put(t, d, "a.txt", "A\rB\r\n")
	normal := a.ok("read", in{"path": "a.txt"}, "1\tA�B")
	want(t, strings.Contains(normal, "\n\\ CR"), false)

	long := strings.Repeat("\r", maxLine+2) + "X\n"
	f = history.Against("a", []byte(long), []byte("ok\n"))
	lines, whole = formatDiffLines(f, 2, true, true)
	want(t, whole, false)
	want(t, lines, "1 was\t"+strings.Repeat("�", maxLine)+" …[the line goes on]\n"+
		fmt.Sprintf("\\ CR at byte offsets 0 1 2 3 and %d more\n1 now\tok", maxLine-4))
}

func TestReadSinceCRKeepsByteCutoff(t *testing.T) {
	const rows = maxText / maxLine
	prefix := strings.Repeat(strings.Repeat("x", maxLine-1)+"\r\n", rows-1)
	used := (rows - 1) * (maxLine - 1)
	for i := 1; i <= rows; i++ {
		used += len(fmt.Sprintf("%d was\t\n", i))
	}
	for _, size := range []int{maxText, maxText + 1} {
		f := history.Against("a", []byte(prefix+strings.Repeat("y", size-used)+"\n"), []byte("z\n"))
		plain, complete := hunks(f, rows+1)
		got, whole := formatDiffLines(f, rows+1, true, true)
		want(t, strings.Count(got, "\\ CRLF\n"), rows-1)
		want(t, strings.ReplaceAll(got, "\\ CRLF\n", ""), plain)
		want(t, whole, complete)
		want(t, whole, size <= maxText)
	}
}
