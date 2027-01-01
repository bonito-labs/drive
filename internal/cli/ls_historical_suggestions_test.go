package cli

import "testing"

func TestLsHistoricalSuggestions(t *testing.T) {
	r := newRig(t)
	r.write("Docs/Readme", "old")
	r.expect(0, "", "Deleted Docs/Readme.", "rm", "Docs/Readme")
	r.write("Docs/README", "new")
	r.write("Docs/Later", "new")

	r.expect(ExitNotFound, "", "There is Docs/Readme.", "ls", "--as-of", "1", "Docs/readme")
	r.expect(ExitNotFound, "", "Docs/later: There is nothing there.", "ls", "--as-of", "1", "Docs/later")
	r.expect(ExitNotFound, "", "There is Docs/README.", "ls", "Docs/readme")

	// An exact match today must not hide a misspelt parent in the past.
	r.expect(0, "", "Deleted the folder Docs with 2 files.", "rm", "-r", "Docs")
	r.write("docs/file", "new")
	r.expect(ExitNotFound, "", "There is Docs.", "ls", "--as-of", "1", "docs/file")
}
