package cli

import "testing"

func TestGrepSkippedFiles(t *testing.T) {
	d := newDesk(t)
	d.at("team", "text.txt", "match\n")
	for i, tc := range []struct{ add, want string }{
		{"", ""},
		{"first.bin", "1 file is not text or is too large and was not searched.\n"},
		{"second.bin", "2 files are not text or are too large and were not searched.\n"},
	} {
		if tc.add != "" {
			d.at("team", tc.add, "match\x00")
		}
		if got := d.ok("grep", "match"); got.errOut != tc.want {
			t.Errorf("%d skipped files: stderr = %q, want %q", i, got.errOut, tc.want)
		}
	}
}
