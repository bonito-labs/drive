package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Windows drops the dots and spaces at the end of a name it is asked to open, so
// "report." would be uploaded with what is in "report".
func TestUploadNamesEndingInDotOrSpace(t *testing.T) {
	r := newRig(t)
	useDrive(t, r, "team")
	root := folder(t, map[string]string{"report": "plain"})
	long := `\\?\` + root + `\`
	if err := os.Mkdir(long+`sub.`, 0o755); err != nil {
		t.Fatal(err)
	}
	made := []string{long + `report.`, long + `note `, long + `sub.\only.txt`}
	for _, name := range made {
		if err := os.WriteFile(name, []byte("other"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Removing the temporary folder cannot name these either.
	t.Cleanup(func() {
		for _, name := range append(made, long+`sub.`) {
			os.Remove(name)
		}
	})

	for _, operand := range []string{root + `\report.`, root + `\report `, long + `report.`, long + `note `} {
		status, _, errOut := r.cli("", "put", "--replace", "--drive", "team", operand, ".")
		if status == 0 || !strings.Contains(errOut, "dot or a space") || r.seq() != 0 {
			t.Errorf("put %q: %d %q, seq %d", operand, status, errOut, r.seq())
		}
	}

	status, _, errOut := r.cli("", "put", "-r", "--drive", "team", root, "put")
	if status == 0 || !strings.Contains(errOut, "dot or a space") || r.seq() != 0 {
		t.Errorf("put -r: %d %q, seq %d", status, errOut, r.seq())
	}
	status, s := r.imported(root, "team/in")
	if status != ExitFailed || s.Sent != 1 || len(s.CannotStore) != 3 {
		t.Fatalf("import: %d %+v", status, s)
	}
	if got := r.read(filepath.ToSlash("in/report")); got != "plain" {
		t.Errorf("report holds %q", got)
	}
}
