package cli

import "testing"

func TestMoveDestinationReplaced(t *testing.T) {
	for _, to := range []string{"archive", "archive/", "archive/final", "archive/new/", "archive/new/final"} {
		t.Run(to, func(t *testing.T) {
			eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
				r.write("draft", "one")
				r.write("archive/b", "two")
				r.watch.race = func() {
					r.rename("archive", "away")
					r.write("archive/c", "three")
				}
				if code, out, msg := r.cli("", "mv", "--json", "draft", to); code != ExitConflict || out != "" || msg == "" {
					t.Errorf("status %d, stdout %q, stderr %q", code, out, msg)
				}
				if got := r.files(); got != "archive/c=three away/b=two draft=one" {
					t.Errorf("moved into a replacement folder: %s", got)
				}
			})
		})
	}
}
