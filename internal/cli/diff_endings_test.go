package cli

import (
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/history"
)

func TestDiffShowsMixedLineEndings(t *testing.T) {
	r := newRig(t)
	r.write("mixed.txt", "A\r\nB\nC\r")
	r.write("mixed.txt", "A\nB\r\nC")
	r.write("mixed.txt", "later\n")

	old := isOutTerminal
	t.Cleanup(func() { isOutTerminal = old })
	terminal := true
	isOutTerminal = func(io.Writer) bool { return terminal }

	read := func(args ...string) string {
		t.Helper()
		status, out, errOut := r.cli("", args...)
		if status != 0 || errOut != "" {
			t.Fatalf("%q: status %d, stderr %q", args, status, errOut)
		}
		return out
	}

	const open = "\\ No newline at end of file\n"
	const hunk = "@@ -1,3 +1,3 @@\n-A\r\n-B\n-C\r\n" + open + "+A\n+B\r\n+C\n" + open
	shown := strings.ReplaceAll(hunk, "\r", "<U+000D>")
	for _, args := range [][]string{{"diff", "mixed.txt", "1", "2"}, {"diff", "--commit", "2"}} {
		if got := read(args...); !strings.HasSuffix(got, shown) {
			t.Errorf("%q: got %q, want suffix %q", args, got, shown)
		}
	}

	var f history.FileDiff
	if err := json.Unmarshal([]byte(read("diff", "--json", "mixed.txt", "1", "2")), &f); err != nil {
		t.Fatal(err)
	}
	want := []history.Line{
		{Op: "-", Text: "A\r"}, {Op: "-", Text: "B"}, {Op: "-", Text: "C\r", Open: true},
		{Op: "+", Text: "A"}, {Op: "+", Text: "B\r"}, {Op: "+", Text: "C", Open: true},
	}
	if len(f.Hunks) != 1 || !slices.Equal(f.Hunks[0].Lines, want) {
		t.Errorf("JSON hunks: %+v", f.Hunks)
	}

	r.write("dos.txt", "A\r\nB\r\n")
	r.write("dos.txt", "A\r\nC\r\n")
	if got := read("diff", "dos.txt"); !strings.HasSuffix(got, "\n A\n-B\n+C\n") {
		t.Errorf("CRLF file: got %q", got)
	}

	terminal = false
	if got := read("diff", "mixed.txt", "1", "2"); !strings.HasSuffix(got, hunk) {
		t.Errorf("piped diff: got %q, want suffix %q", got, hunk)
	}
}
