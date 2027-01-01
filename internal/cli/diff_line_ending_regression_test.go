package cli

import (
	"io"
	"strings"
	"testing"
)

func TestUndoPreviewShowsLineEndingOnlyChange(t *testing.T) {
	r := newRig(t)
	r.write("memo", "same\n")
	r.write("memo", "same\r\n")
	person(t)
	old := isOutTerminal
	isOutTerminal = func(io.Writer) bool { return true }
	t.Cleanup(func() { isOutTerminal = old })

	status, out, errOut := r.cli("", "undo", "2", "--dry-run")
	if status != 0 || errOut != "" || !strings.Contains(out, "-same<U+000D>\n+same\n") {
		t.Fatalf("undo preview: %d, %q, %q", status, out, errOut)
	}
}
