package cli

import (
	"encoding/json"
	"testing"

	"github.com/bonito-labs/drive/internal/history"
)

func TestExplicitDiffLabelsBothRevisionsWithoutHunks(t *testing.T) {
	r := newRig(t)
	r.write("old", "draft\n")
	r.expect(0, "old -> plan\n", "", "mv", "old", "plan")
	setDraftFile(t, r.seed, "plan", "draft\n", true)
	r.write("plan", "\x00a")
	r.write("plan", "\x00b")
	r.write("plan", "one\n")
	r.write("plan", "two\n")
	r.write("plan", "current\n")

	r.says(0, "", "plan: rev 1 -> rev 2  Nothing in it changed.\n", "diff", "plan", "1", "2")
	r.says(0, "", "plan: rev 2 -> rev 3  It can be run as a program now.\n", "diff", "plan", "2", "3")
	r.says(0, "", "plan: rev 4 -> rev 5  Changed, still 2 bytes.\n", "diff", "plan", "4", "5")
	r.says(0, "", "plan: rev 5 -> rev 4  Changed, still 2 bytes.\n", "diff", "plan", "5", "4")

	r.says(0, "", `plan: 1 line added, 1 line removed.
--- plan	rev 6, Ann (laptop), TIME
+++ plan	rev 7, Ann (laptop), TIME
@@ -1,1 +1,1 @@
-one
+two
`, "diff", "plan", "6", "7")
	r.says(0, "", "plan: Nothing in it changed.\n", "diff", "plan", "8")
	r.says(0, "", "plan: Moved from old.\n", "diff", "--commit", "2")

	status, out, stderr := r.cli("", "diff", "--json", "plan", "4", "5")
	var f history.FileDiff
	if status != 0 || stderr != "" || json.Unmarshal([]byte(out), &f) != nil ||
		f.Summary != "Changed, still 2 bytes." || f.Kind != history.BinaryDiff ||
		f.From == nil || f.To == nil || f.From.Rev != 4 || f.To.Rev != 5 {
		t.Fatalf("status %d, stdout %q, stderr %q", status, out, stderr)
	}
}
