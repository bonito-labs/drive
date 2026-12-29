package cli

import (
	"io"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestUndoPreviewTellsPeopleOfOneNameApart(t *testing.T) {
	r := newRig(t)
	person(t)
	old := isOutTerminal
	isOutTerminal = func(io.Writer) bool { return true }
	t.Cleanup(func() { isOutTerminal = old })
	for _, a := range []api.Actor{{User: "u1", Label: "laptop"}, {User: "u7", Label: "laptop"}, {User: "u7", Label: "Codex"}} {
		a.Name, a.Session = "Ada", "job"
		r.seed = r.mem.Open(apitest.Grant{Actor: a})
		r.write(a.User+a.Label, "one\n")
	}
	for _, c := range [][]string{{"1", "2", "Ada (laptop) [u1]  session job", "Ada (laptop) [u7]  session job"}, {"1", "3", "Ada (laptop) [u1]", "Ada (Codex) [u7]"}} {
		status, _, prompt := r.cli("n\n", "undo", c[0], c[1])
		if status != 0 || !strings.Contains(prompt, c[2]) || !strings.Contains(prompt, c[3]) {
			t.Fatalf("two people: %d, %q", status, prompt)
		}
	}
	if status, _, prompt := r.cli("n\n", "undo", "2", "3"); status != 0 || strings.Contains(prompt, "[u") {
		t.Fatalf("one person: %d, %q", status, prompt)
	}
}
