package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExportImportRoundTrips(t *testing.T) {
	r := newRig(t)
	r.write("one/file", "text")
	r.write("one/sub/"+exportMark, "mine")
	from := "x/one"
	for _, to := range []string{"two", "three"} {
		out := t.TempDir()
		if n, _, errOut := r.cli("", "export", out, from); n != 0 {
			t.Fatal(errOut)
		}
		n, said, errOut := r.cli("", "import", out, "x/"+to)
		if n != 0 {
			t.Fatal(said, errOut)
		}
		t.Log(said + errOut)
		from = "x/" + to
	}
	last := t.TempDir()
	if n, _, errOut := r.cli("", "export", last, from); n != 0 {
		t.Fatal(errOut)
	}
	if r.read("three/file") != "text" || r.read("three/sub/"+exportMark) != "mine" {
		t.Error("content was lost")
	}
	if _, err := os.Stat(filepath.Join(last, exportMark+" (2)")); !os.IsNotExist(err) {
		t.Errorf("the record came along as a file: %v", err)
	}
}
