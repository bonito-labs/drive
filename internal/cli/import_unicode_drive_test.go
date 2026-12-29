package cli

import (
	"strconv"
	"strings"
	"testing"
)

func TestImportUnicodeDriveCollisions(t *testing.T) {
	r := newRig(t)
	useDrive(t, r, "team")
	r.write("Strasse.txt", "saved")
	r.write("Strasse/item", "kept")
	seq := r.seq()
	const incoming = "Stra\u00dfe.txt"
	root := folder(t, map[string]string{incoming: "other"})

	// The existing name is on the drive, not in the local walk.
	status, out, errOut := r.cli("", "import", root)
	if status != ExitFailed || !strings.Contains(out, "Unicode") ||
		!strings.Contains(out, strconv.QuoteToASCII(incoming)) ||
		!strings.Contains(out, strconv.QuoteToASCII("Strasse.txt")) {
		t.Fatalf("existing name: exit %d, stdout %q, stderr %q", status, out, errOut)
	}
	status, s := r.imported("--replace", root)
	if status != ExitFailed || s.Sent != 0 || len(s.CaseClash) != 1 ||
		s.CaseClash[0].Path != incoming || !strings.Contains(s.CaseClash[0].Error, "Unicode") {
		t.Fatalf("existing name with --replace: %d %+v", status, s)
	}

	r.expect(ExitConflict, "", "Unicode normalization and case folding", "import", "--dry-run", root, "team/Stra\u00dfe")
	r.expect(ExitConflict, "", "differs from STRASSE only in case", "import", "--dry-run", root, "team/STRASSE")
	if r.seq() != seq || r.read("Strasse.txt") != "saved" || r.read("Strasse/item") != "kept" {
		t.Fatal("a refused import changed the drive")
	}
}
