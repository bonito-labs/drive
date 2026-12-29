package cli

import (
	"bufio"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/history"
)

func TestDiffDistinguishesLiteralCarriageReturnMarker(t *testing.T) {
	const header = "@@ -1,1 +1,1 @@\n"
	const quoted = "\\ Lines quoted to show carriage returns as \\r\n"
	for _, tt := range []struct{ before, after, want string }{
		{"A<U+000D>", "A\r", quoted + "-\"A<U+000D>\"\n+\"A\\r\"\n"},
		{"A\r", "A<U+000D>", quoted + "-\"A\\r\"\n+\"A<U+000D>\"\n"},
		{"A<U+000D>\r", "A\r<U+000D>", quoted + "-\"A<U+000D>\\r\"\n+\"A\\r<U+000D>\"\n"},
		{"A<U+000D>\\r", "A<U+000D>\r", quoted + "-\"A<U+000D>\\\\r\"\n+\"A<U+000D>\\r\"\n"},
		{"A\tB\r", "A\tB", "-A\tB<U+000D>\n+A\tB\n"},
	} {
		f := history.Against("text", []byte(tt.before+"\n"), []byte(tt.after+"\n"))
		for _, raw := range []bool{false, true} {
			var out strings.Builder
			w := bufio.NewWriter(&out)
			for _, h := range f.Hunks {
				writeHunk(w, h, raw, carriageReturn)
			}
			if err := w.Flush(); err != nil {
				t.Fatal(err)
			}
			want := tt.want
			if raw {
				want = "-" + tt.before + "\n+" + tt.after + "\n"
			}
			if got := out.String(); got != header+want {
				t.Errorf("%q to %q raw=%t: got %q, want %q", tt.before, tt.after, raw, got, header+want)
			}
		}
	}
}
