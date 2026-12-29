package mcp

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/history"
)

func TestFinalNewlineDiffLimits(t *testing.T) {
	const marker = `\ No newline at end of file`
	const clipped = "(cut here; read the file for the rest)"
	diff := func(a, b string) history.FileDiff {
		return history.Against("a.txt", []byte(a), []byte(b))
	}

	t.Run("own side numbers and a cutoff after the old line", func(t *testing.T) {
		f := diff("keep\nold", "extra\nkeep\nnew\n")
		prefix := "1 now\textra\n2\tkeep\n2 was\told\n" + marker + "\n"
		got, whole := formatDiffLines(f, 4, true, true)
		want(t, got, prefix+"3 now\tnew")
		want(t, whole, true)
		got, whole = formatDiffLines(f, 3, true, true)
		want(t, got, prefix+clipped)
		want(t, whole, false)
		// Edit notes and refusal excerpts keep their original text.
		got, whole = changedOnly(f)
		want(t, got, "1 now\textra\n2 was\told\n3 now\tnew")
		want(t, whole, true)
		got, whole = hunks(f, 60)
		want(t, got, "1 now\textra\n2\tkeep\n2 was\told\n3 now\tnew")
		want(t, whole, true)
	})

	t.Run("omitted context gets no marker", func(t *testing.T) {
		f := diff("old\nend", "new\nend")
		got, whole := formatDiffLines(f, 3, true, true)
		want(t, got, "1 was\told\n1 now\tnew\n2\tend\n"+marker)
		want(t, whole, true)
		got, whole = changedOnly(f)
		want(t, got, "1 was\told\n1 now\tnew")
		want(t, whole, true)
		want(t, short(f, 2), "    1 was\told\n    1 now\tnew\n")
	})

	t.Run("history only marks displayed lines", func(t *testing.T) {
		got := short(diff("a\nb\nc\nd", "e\nf\ng"), maxCommitLines)
		want(t, strings.Count(got, "\t"), maxCommitLines)
		want(t, strings.Count(got, marker), 1)
		want(t, strings.Contains(got, "3 now\tg\n    "+marker+"\n    (1 more changed"), true)
		want(t, strings.Contains(got, "4 was"), false)
	})

	t.Run("UTF-8 clipping leaves the marker separate", func(t *testing.T) {
		old := strings.Repeat("x", maxShortLine-1)
		want(t, short(diff(old+"é", "y\n"), 2), "    1 was\t"+old+" …\n    "+marker+"\n    1 now\ty\n")
		old = strings.Repeat("x", maxLine-1)
		got, whole := formatDiffLines(diff(old+"é", "y\n"), 2, true, true)
		want(t, whole, false)
		want(t, got, "1 was\t"+old+" …[the line goes on]\n"+marker+"\n1 now\ty")
	})

	t.Run("read markers preserve the file text cutoff", func(t *testing.T) {
		const rows = maxText / maxLine
		prefix := strings.Repeat(strings.Repeat("x", maxLine)+"\n", rows-1)
		used := (rows - 1) * maxLine
		for i := 1; i <= rows; i++ {
			used += len(fmt.Sprintf("%d was\t\n", i))
		}
		for _, size := range []int{maxText, maxText + 1} {
			f := diff(prefix+strings.Repeat("y", size-used), "z\n")
			plain, complete := hunks(f, rows+1)
			got, whole := formatDiffLines(f, rows+1, true, true)
			want(t, strings.Index(got, marker), size)
			want(t, strings.Replace(got, marker+"\n", "", 1), plain)
			want(t, whole, complete)
			want(t, whole, size <= maxText)
		}
	})
}
