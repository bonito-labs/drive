package history

import (
	"context"
	"fmt"
	"testing"
)

func TestUndoPartOfAFile(t *testing.T) {
	for _, name := range []string{"a.md", "a.txt", "a.go"} {
		d := newDrive(t)
		d.write(name, lines(1, 20))
		d.as(robot).write(name, lines(1, 20, "3", "three", "9", "nine", "15", "fifteen"))
		d.as(bob).write(name, lines(1, 20, "3", "three", "9", "nine and bob", "15", "fifteen", "19", "bob"))
		before := d.tree()

		if name == "a.go" {
			for range 2 {
				result := d.undo(Selection{Session: "s1"})
				d.want(before)
				if len(result.Done) != 0 || len(result.Commits) != 0 ||
					len(result.Left) != 1 || result.Left[0].Path != name || result.Left[0].Lines != "" {
					t.Fatalf("%+v", result)
				}
			}
			continue
		}
		result := d.undo(Selection{Session: "s1"})
		d.want(fmt.Sprintf("%s %q\n", name, lines(1, 20, "9", "nine and bob", "19", "bob")))
		if len(result.Done) != 1 || result.Done[0].Action != Merged || len(result.Commits) != 1 ||
			len(result.Left) != 1 || result.Left[0].Path != name || result.Left[0].Lines != "9" {
			t.Fatalf("%+v", result)
		}
		again := d.undo(Selection{Session: "s1"})
		if len(again.Done) != 0 || len(again.Left) != 1 || again.Left[0].Lines != "9" {
			t.Fatalf("again: %+v", again)
		}
		d.undo(Selection{Seqs: result.Commits})
		d.want(before)
	}
}

func TestUndoCodeWithLaterEdits(t *testing.T) {
	// The word "read" already occurs in a message before the method exists.
	const header = "package p\n\nconst message = \"read\"\n\ntype file struct{}\n\n"
	const method = "func (file) read() int { return 7 }\n\n"
	const gap = "func limit() int { return 10 }\n\n"
	const old = "func size(f file) int { return 1 }\n"
	const call = "func size(f file) int { return f.read() }\n"
	const later = "func size(f file) int { return f.read() + 1 }\n"
	for _, overlap := range []bool{true, false} {
		d := newDrive(t)
		d.write("file.go", header+gap+old)
		d.as(robot).write("file.go", header+method+gap+call)
		if overlap {
			d.as(bob).write("file.go", header+method+gap+later)
		} else {
			d.as(bob).write("file.go", "// Package p counts bytes.\n"+header+method+gap+call)
		}
		before := d.tree()
		result := d.undo(Selection{Session: "s1"})
		if overlap {
			d.want(before)
			if len(result.Done) != 0 || len(result.Commits) != 0 ||
				len(result.Left) != 1 || result.Left[0].Path != "file.go" || result.Left[0].Lines != "" {
				t.Fatalf("%+v", result)
			}
			continue
		}
		d.want(fmt.Sprintf("file.go %q\n", "// Package p counts bytes.\n"+header+gap+old))
		if len(result.Done) != 1 || result.Done[0].Action != Merged || len(result.Commits) != 1 || len(result.Left) != 0 {
			t.Fatalf("%+v", result)
		}
		d.undo(Selection{Seqs: result.Commits})
		d.want(before)
	}
}

// Undo once said nothing at all and left the agent's line where Bob had put it.
func TestUndoSaysWhenSomeoneMovedTheLine(t *testing.T) {
	d := newDrive(t)
	d.write("setup.py", lines(1, 9))
	d.as(robot).write("setup.py", lines(1, 9, "3", "line 3\nrobot()"))
	d.as(bob).write("setup.py", lines(1, 9, "6", "line 6\nrobot()", "9", "bob()"))
	before := d.tree()
	result := d.undo(Selection{Session: "s1"})
	d.want(before)
	if len(result.Done) != 0 || len(result.Left) != 1 || result.Left[0].Path != "setup.py" {
		t.Fatalf("%+v", result)
	}
}

func TestUndoNamesTheLinesAsTheyEndUp(t *testing.T) {
	d := newDrive(t)
	d.write("a.md", lines(1, 20))
	d.as(robot).write("a.md", lines(1, 20, "3", "three\nmore\nmore still", "12", "twelve"))
	d.as(bob).write("a.md", lines(1, 20, "3", "three\nmore\nmore still", "12", "bob's"))
	d.as(bob).write("a.md", lines(1, 20, "1", "title\n\nline 1", "3", "three\nmore\nmore still", "12", "bob's"))
	result := d.undo(Selection{Session: "s1"})
	d.want(fmt.Sprintf("a.md %q\n", lines(1, 20, "1", "title\n\nline 1", "12", "bob's")))
	if len(result.Left) != 1 || result.Left[0].Lines != "14" {
		t.Fatalf("%+v", result.Left)
	}
}

// Where the places of a change hang together, the whole file stays.
func TestUndoLeavesAFileThatCannotBeSplit(t *testing.T) {
	rows := func(a, b string) string { return "id,v\n1," + a + "\n2,x\n3,x\n4,x\n5,x\n6," + b + "\n" }
	object := func(a, b string) string {
		return "{\n  \"a\": " + a + ",\n  \"c\": 1,\n  \"d\": 1,\n  \"e\": 1,\n  \"b\": " + b + "\n}\n"
	}
	keys := func(a, b string) string { return "a: " + a + "\nc: 1\nd: 1\ne: 1\nb: " + b + "\n" }
	code := func(change ...string) string { return lines(1, 20, change...) }
	for _, c := range []struct{ name, path, was, agent, later string }{
		{"a table", "a.csv", rows("x", "x"), rows("robot", "robot"), rows("bob", "robot")},
		{"an object", "a.json", object("1", "1"), object("2", "2"), object("3", "2")},
		{"settings in YAML", "a.yaml", keys("1", "1"), keys("2", "2"), keys("3", "2")},
		{"a moved line", "a.go", code(), code("2", "", "9", "nine", "15", "line 2\nline 15"), code("2", "", "9", "bob", "15", "line 2\nline 15")},
		{"a block opened and closed apart", "a.go", code(), code("2", "if ready {", "9", "nine", "15", "}"), code("2", "if ready {", "9", "bob", "15", "}")},
		{"a new name used elsewhere", "a.go", code(), code("2", "limit := 3", "9", "use(limit)"), code("2", "limit := 3", "9", "use(limit) // bob")},
		{"a name that stays gone", "a.go", code("2", "limit := 3", "9", "use(limit)"), code("2", "", "9", "nine"), code("2", "bob", "9", "nine")},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newDrive(t)
			d.write(c.path, c.was)
			d.as(robot).write(c.path, c.agent)
			d.as(bob).write(c.path, c.later)
			before := d.tree()
			result, err := Undo(context.Background(), d, Selection{Session: "s1"}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			d.want(before)
			if len(result.Done) != 0 || len(result.Left) != 1 || result.Left[0].Lines != "" {
				t.Fatalf("%+v", result)
			}
		})
	}
}
