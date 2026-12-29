package cli

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestLsAsOfStopsAtRequestedFile(t *testing.T) {
	r := newRig(t)
	for _, name := range []string{"d/a", "d/b", "d/c"} {
		r.write(name, name)
	}
	later := false
	r.drive = failList{pages{r.drive}, func(opt api.ListOptions) bool {
		if opt.Cursor != "" {
			later = true
			return true
		}
		return false
	}}
	r.expect(0, "d/a\n", "", "ls", "--as-of", "3", "d/a")
	if later {
		t.Fatal("asked for another page after printing the only requested file")
	}
	// A file we have not reached yet must still report the real failure.
	r.expect(ExitFailed, "", "connection lost", "ls", "--as-of", "3", "d/c")
}
