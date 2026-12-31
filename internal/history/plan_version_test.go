package history

import (
	"fmt"
	"strings"
	"testing"
)

// A client applies what a server of another version may have planned.
func TestPlanVersion(t *testing.T) {
	const version = 0
	const mark = "2301ef7d76c81621f5acbe4c5593913b9605152cf1a1ab71625c54273d520041"
	const plan = `[7 8 9 10 11 12 13] This covers every selected save in session s1 by Ada (Claude Code), even from other programs using the same folder or sign-in. They cannot be undone separately.
restored deleted.md "" "It comes back from the trash."
deleted made.md "" "It was not there before, so it goes to the trash."
merged merged.md "" "The change is taken out. Later edits by Bob stay."
moved moved.md "" "It goes back here from there.md."
merged partial.md "" "Part of the change is taken out. Later edits by Bob stay."
reverted reverted.md "" "It gets its earlier content back."
left left.md "" "Bob changed the same part later."
left partial.md "9" "Only partly undone. What is at line 9 stays to keep later edits by Bob."
`
	d := newDrive(t)
	d.write("reverted.md", "old")
	d.write("merged.md", lines(1, 9))
	d.write("partial.md", lines(1, 20))
	d.write("deleted.md", "gone")
	d.write("moved.md", "here")
	d.write("left.md", "one\n")
	agent := d.as(robot)
	agent.write("reverted.md", "new")
	agent.write("merged.md", lines(1, 9, "2", "robot"))
	agent.write("partial.md", lines(1, 20, "3", "three", "9", "nine"))
	agent.remove("deleted.md")
	agent.move("moved.md", "there.md")
	agent.write("left.md", "two\n")
	agent.write("made.md", "made")
	d.as(bob).write("merged.md", lines(1, 9, "2", "robot", "8", "bob"))
	d.as(bob).write("partial.md", lines(1, 20, "3", "three", "9", "nine and bob"))
	d.as(bob).write("left.md", "three\n")
	r, err := Undo(t.Context(), d, Selection{Session: robot.Session}, Options{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	fmt.Fprintln(&got, r.Seqs, r.Scope)
	for _, s := range append(r.Done, r.Left...) {
		fmt.Fprintf(&got, "%s %s %q %q\n", s.Action, s.Path, s.Lines, s.Text)
	}

	review := &planReview{scope: [3]string{"drive", "epoch", "folder"}}
	step := Step{ID: "e1", Path: "a.md", Action: Deleted, Text: "Text.", SharedCreate: true}
	g := goal{undoes: []int64{3, 5}, targets: []*target{{id: "e1", rev: 5}}}
	p := planned{done: map[string]Step{"e1": step}, left: []Step{{ID: "e2", Path: "b.md", Action: Left, Text: "Why.", Lines: "4"}}, along: map[string]int64{}}
	id, err := review.check(g, p, Options{DryRun: true}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != plan || id != mark || PlanVersion != version {
		t.Fatalf("Undo plans something else now. If that is meant, raise PlanVersion and update this test, or a client and a server of different versions refuse each other's previews.\n%s\n%s", id, got.String())
	}
}
