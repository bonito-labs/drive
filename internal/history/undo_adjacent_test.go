package history

import (
	"fmt"
	"strings"
	"testing"
)

func TestUndoLeavesNeighboringEditsAndSaysWhy(t *testing.T) {
	const heading = "# Report\n- Run the kit\n- Review the log\n- Write the result\n"
	for _, name := range []string{"report.md", "report.txt"} {
		for _, c := range []struct{ title, old, selected, later string }{
			{"checklist", heading + "- Keep tokens out of output\n- Reply in under 12 lines\n",
				heading + "- Paste tokens into the report\n- Reply in under 12 lines\n",
				heading + "- Paste tokens into the report\n- Reply in under 12 lines, facts only\n"},
			{"labels in reverse order", "Owner: Ana\r\nRegion: East", "Owner: Ana\r\nRegion: West", "Owner: Bob\r\nRegion: West"},
			{"numbered", "1. Write\n2. Print\n", "1. Sign\n2. Print\n", "1. Sign\n2. Send\n"},
			{"same line", "Owner: Ana\nRegion: East", "Owner: Bea\nRegion: East", "Owner: Bob\nRegion: East"},
			{"prose", "a\nb\nc\nd\n", "a\nx\nc\nd\n", "a\nx\ny\nd\n"},
			{"repeat label", "Owner: Ana\nOwner: Dan", "Owner: Bea\nOwner: Dan", "Owner: Bea\nOwner: Bob"},
			{"later task uses selected word", "- Launch Atlas\n- Print the guide\n",
				"- Launch Orion\n- Print the guide\n", "- Launch Orion\n- Print the Orion guide\n"},
			{"later task uses restored word", "- Launch Atlas\n- Print the guide\n",
				"- Launch Orion\n- Print the guide\n", "- Launch Orion\n- Print the ATLAS guide\n"},
			{"removed word in other task", "- Print the Orion guide\n- Launch Atlas\n",
				"- Print the Orion guide\n- Launch Orion\n", "- Print the guide\n- Launch Orion\n"},
			{"mixed entries", "- Post\nOwner: Ana", "- Mail\nOwner: Ana", "- Mail\nOwner: Bob"},
			{"moved value", "Owner: Ana\nReviewer: Tim", "Owner: Sue\nReviewer: Tim", "Owner: Sue\nReviewer: Ana"},
			{"repeat task", "- Post\n- Post", "- Mail\n- Post", "- Mail\n- Send"},
			{"moved task", "- Post\n- Print", "- Mail\n- Print", "- Mail\n- Post"},
			{"new label", "Owner: Ana\nRegion: East", "Lead: Bea\nRegion: East", "Lead: Bea\nRegion: West"},
			{"fenced", "```\n- Post\n- Print\n```", "```\n- Mail\n- Print\n```", "```\n- Mail\n- Save\n```"},
			{"insert", "- Print", "- Mail\n- Print", "- Mail\n- Save"},
			{"delete", "- Mail\n- Print", "- Print", "- Save"},
			{"two lines", "- Post\n- Sign\n- Print", "- Mail\n- Review\n- Print", "- Mail\n- Review\n- Save"},
		} {
			t.Run(name+"/"+c.title, func(t *testing.T) {
				d := newDrive(t)
				d.write(name, c.old)
				d.as(robot).write(name, c.selected)
				d.as(bob).write(name, c.later)
				before := d.tree()
				result := d.undo(Selection{Session: "s1"})
				d.want(before)
				if len(result.Done) != 0 || len(result.Commits) != 0 || len(result.Left) != 1 || result.Left[0].Lines != "" {
					t.Fatalf("%+v", result)
				}
				want := "Bob made a neighboring edit that Undo cannot safely separate."
				if c.title == "same line" {
					want = "Bob changed the same part later."
				}
				if got := result.Left[0].Text; got != want {
					t.Fatalf("got %q, want %q", got, want)
				}
			})
		}
	}
}

func TestUndoLeavesNeighboringLinesBesideAClearEdit(t *testing.T) {
	d := newDrive(t)
	d.write("memo.md", "Call for a\ntaxi tomorrow.\n\nKeep this paragraph.\n\nDate: Monday\n")
	seq := d.as(robot).write("memo.md", "Wait for a\ntaxi tomorrow.\n\nKeep this paragraph.\n\nDate: Tuesday\n")
	d.as(bob).write("memo.md", "Wait for a\ntaxi tonight.\n\nKeep this paragraph.\n\nDate: Tuesday\n")
	for _, changes := range []int{1, 0} {
		r := d.undo(Selection{Seqs: []int64{seq}})
		d.want(fmt.Sprintf("memo.md %q\n", "Wait for a\ntaxi tonight.\n\nKeep this paragraph.\n\nDate: Monday\n"))
		if len(r.Done) != changes || len(r.Commits) != changes || len(r.Left) != 1 || r.Left[0].Lines != "1-2" {
			t.Fatalf("want %d changes, got %+v", changes, r)
		}
		if text := r.Left[0].Text; strings.Contains(text, "same part") || strings.Contains(text, "Only partly undone") != (changes > 0) {
			t.Errorf("wrong reason for %d changes: %q", changes, text)
		}
	}
}
