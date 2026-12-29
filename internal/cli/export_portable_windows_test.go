package cli

import (
	"strings"
	"testing"
)

// A successful import can still omit a whole folder if export gave it a
// local-only name. Check the bytes under the names Windows can store.
func TestExportWindowsNamesRoundTrip(t *testing.T) {
	r := newRig(t)
	wide := strings.Repeat("界", 83)
	r.write("node?modules/one", "one")
	r.write("node?modules/two", "two")
	r.write(".?note", "memo")
	r.write(wide+"?.txt", "first")
	r.write(wide+"|.txt", "second")

	out := t.TempDir()
	if status, s := exportInto(t, r, out); status != 0 || s.Written != 5 || len(s.Renamed) != 4 {
		t.Fatalf("export: %d %+v", status, s)
	}
	for i := range 2 {
		status, s := r.imported(out, "x/copy")
		if status != 0 || s.Found != 5 || s.Sent != 5*(1-i) || s.Same != 5*i || len(s.LeftOut) != 1 || s.LeftOut[exportMark] != 1 {
			t.Fatalf("import %d: %d %+v", i+1, status, s)
		}
	}
	for path, want := range map[string]string{
		"_node_modules/one":                  "one",
		"_node_modules/two":                  "two",
		"_._note":                            "memo",
		wide + "_.txt":                       "first",
		strings.Repeat("界", 82) + " (2).txt": "second",
	} {
		if got := r.read("copy/" + path); got != want {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
}
