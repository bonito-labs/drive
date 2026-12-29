package history

import (
	"strings"
	"testing"
)

func TestDiffSizesThatRoundAlike(t *testing.T) {
	d := newDrive(t)
	one := d.write("data.bin", "\x00"+strings.Repeat("a", 65_300))
	id := d.entry("data.bin").ID
	two := d.write("data.bin", "\x00"+strings.Repeat("a", 65_301))
	three := d.write("data.bin", "\x00"+strings.Repeat("b", 65_301))
	for _, tc := range []struct {
		from, to int64
		want     string
	}{
		{one, two, "Was 65301 bytes, is 65302 bytes."},
		{two, three, "Changed, still 65.3 KB."},
	} {
		f, err := Diff(t.Context(), d, id, tc.from, tc.to)
		if err != nil || f.Summary != tc.want {
			t.Errorf("%d to %d: %v %q, want %q", tc.from, tc.to, err, f.Summary, tc.want)
		}
	}
}
