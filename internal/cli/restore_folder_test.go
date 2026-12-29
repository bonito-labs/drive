package cli

import "testing"

func TestRestoreOfAFolderRevisionIsRefused(t *testing.T) {
	r := newRig(t)
	r.write("docs/a.md", "1")
	r.expect(1, "", "A revision is for a file.", "restore", "--rev", "1", "docs")
}
