package cli

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
)

// answersLate changes something while the person thinks, then says yes.
type answersLate struct {
	change func()
	answer io.Reader
}

func (a *answersLate) Read(p []byte) (int, error) {
	if a.change != nil {
		a.change()
		a.change = nil
	}
	return a.answer.Read(p)
}

// What the draft has again as the drive has it does not differ, so it is not
// said to stay in the draft.
func TestDraftAcceptOfAFolderThatIsThereAgain(t *testing.T) {
	d := newDesk(t)
	d.at("team", "docs/a.txt", "a\n")
	d.at("team", "keep.txt", "keep\n")
	d.ok("draft", "new", "work")
	draft, err := d.owner.Open(t.Context(), "team/work")
	if err != nil {
		t.Fatal(err)
	}
	d.ok("rm", "-r", "--drive", "team/work", "docs")
	setDraftFile(t, draft, "keep.txt", "kept\n", false)
	old := isTerminal
	isTerminal = func(io.Reader) bool { return true }
	defer func() { isTerminal = old }()
	in := &answersLate{change: func() { d.at("team", "docs/b.txt", "b\n") }, answer: strings.NewReader("y\n")}
	var out, errOut bytes.Buffer
	status := run(context.Background(), Env{Stdin: in, Stdout: &out, Stderr: &errOut, Getenv: func(k string) string { return d.vars[k] }}, []string{"draft", "accept", "work"})
	if review := draftShown(t, d, "work"); len(review.Changed) != 0 {
		t.Fatalf("still differs: %+v", review.Changed)
	}
	if status != ExitConflict || strings.Contains(out.String(), "stay in the draft") || !strings.Contains(out.String(), "not accepted") || !strings.Contains(out.String(), "so it was not deleted") {
		t.Errorf("status %d\n%s%s", status, out.String(), errOut.String())
	}
}
