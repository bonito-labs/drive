package cli

import "testing"

func TestHistoryInputsRejectsBy(t *testing.T) {
	r := newRig(t)
	r.write("report.md", "summary")
	r.expect(ExitUsage, "", "use --inputs without --by.", "history", "--inputs", "--by", "Bo", "report.md")
}
