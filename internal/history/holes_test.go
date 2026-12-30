package history

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// meanwhile runs something just before the next commit.
type meanwhile struct {
	api.Drive
	do func()
}

func (m *meanwhile) Commit(ctx context.Context, r api.CommitRequest) (api.CommitResult, error) {
	if do := m.do; do != nil {
		m.do = nil
		do()
	}
	return m.Drive.Commit(ctx, r)
}

func (d *drive) run(path string, exec bool) {
	d.Helper()
	e := d.entry(path)
	data, err := apitest.ReadAll(context.Background(), d, e.ID, e.Rev)
	if err != nil {
		d.Fatal(err)
	}
	d.commit(api.Op{Kind: api.OpPut, Path: path, Base: e.Rev, Exec: exec, Content: &api.Content{Size: int64(len(data)), Inline: data}})
}

func (d *drive) back(id string) {
	d.Helper()
	page, err := d.List(context.Background(), api.ListOptions{Deleted: true})
	if err != nil {
		d.Fatal(err)
	}
	for _, e := range page.Entries {
		if e.ID == id {
			d.commit(api.Op{Kind: api.OpRestore, ID: id, Base: e.Rev})
		}
	}
}

func steps(all []Step) string {
	var out []string
	for _, s := range all {
		out = append(out, string(s.Action)+" "+s.Path)
	}
	return strings.Join(out, ", ")
}

func on(t *testing.T, name string, f func(t *testing.T, d *drive)) {
	t.Run(name, func(t *testing.T) { f(t, newDrive(t)) })
	t.Run(name+" on the real store", func(t *testing.T) { f(t, realDrives(t)(t)) })
}

// Each of these once lost work or said something that was not so.
func TestUndoHoles(t *testing.T) {
	ctx := context.Background()
	session := Selection{Session: "s1"}
	on(t, "a folder with something that stays", func(t *testing.T, d *drive) {
		d.write("notes.txt", "mine\n")
		d.as(robot).move("notes.txt", "archive/notes.txt")
		d.write("notes.txt", "new\n")
		r := d.undo(session)
		d.want("archive/\narchive/notes.txt \"mine\\n\"\nnotes.txt \"new\\n\"\n")
		if steps(r.Left) != "left archive, left archive/notes.txt" || len(r.Done) > 0 {
			t.Fatalf("%v %v", r.Done, r.Left)
		}
	})
	for _, restored := range []bool{false, true} {
		on(t, fmt.Sprintf("a file edited and deleted in one save, restored %t", restored), func(t *testing.T, d *drive) {
			d.write("a.md", "ada\n")
			a := d.entry("a.md")
			d.as(robot).commit(
				api.Op{Kind: api.OpPut, ID: a.ID, Base: a.Rev, Content: &api.Content{Size: 6, Inline: []byte("robot\n")}},
				api.Op{Kind: api.OpDelete, ID: a.ID, Base: a.Rev},
			)
			if restored {
				d.as(bob).back(a.ID)
				d.want("a.md \"robot\\n\"\n")
			}
			r := d.undo(session)
			d.want("a.md \"ada\\n\"\n")
			if len(r.Left) > 0 {
				t.Fatalf("%v %v", r.Done, r.Left)
			}
		})
	}
	on(t, "what a folder in it takes along", func(t *testing.T, d *drive) {
		d.as(robot).write("x/b", "agent\n")
		d.write("x/z/a", "ada\n")
		z := d.entry("x/z").ID
		d.as(bob).remove("x/z")
		d.as(robot).back(z)
		r := d.undo(session)
		d.want("")
		if len(r.Left) > 0 {
			t.Fatal(r.Left)
		}
	})
	on(t, "someone was faster", func(t *testing.T, d *drive) {
		d.write("a.txt", lines(1, 20))
		d.as(robot).write("a.txt", lines(1, 20, "2", "agent"))
		d.as(bob).write("a.txt", lines(1, 20, "2", "agent", "18", "bob"))
		r, err := Undo(ctx, &meanwhile{d.Drive, func() { d.as(bob).write("a.txt", lines(1, 20, "18", "bob")) }}, session, Options{})
		if err != nil || len(r.Commits) > 0 || len(r.Done) > 0 {
			t.Fatal(r, err)
		}
	})
	on(t, "a folder renamed in that moment", func(t *testing.T, d *drive) {
		d.write("docs/a.txt", "a\n")
		d.write("docs/b.txt", "b\n")
		d.as(robot).remove("docs/a.txt")
		d.as(robot).move("docs/b.txt", "b.txt")
		r, err := Undo(ctx, &meanwhile{d.Drive, func() { d.as(bob).move("docs", "papers") }}, session, Options{})
		if err != nil || len(r.Left) > 0 {
			t.Fatal(r, err)
		}
		d.want("papers/\npapers/a.txt \"a\\n\"\npapers/b.txt \"b\\n\"\n")
	})
	on(t, "a file that may be run", func(t *testing.T, d *drive) {
		d.write("run.sh", "a\n")
		d.write("gone.sh", "a\n")
		d.as(robot).write("run.sh", "b\n")
		d.as(robot).write("gone.sh", "b\n")
		d.as(bob).run("run.sh", true)
		d.as(bob).run("gone.sh", true)
		d.as(robot).remove("gone.sh")
		d.undo(session)
		d.want("gone.sh \"a\\n\"\nrun.sh \"a\\n\"\n")
		if !d.entry("run.sh").Exec || !d.entry("gone.sh").Exec {
			t.Fatal("it may not be run any more")
		}
	})
	on(t, "after a part was undone", func(t *testing.T, d *drive) {
		d.as(robot).write("out/f", "1\n")
		d.undo(Selection{Seqs: []int64{d.as(robot).write("out/f", "2\n")}})
		d.want("out/\nout/f \"1\\n\"\n")
		r := d.undo(session)
		d.want("")
		if len(r.Left) > 0 {
			t.Fatal(r.Left)
		}
	})
	on(t, "in a part of what a folder held", func(t *testing.T, d *drive) {
		d.write("p/q/f", "x\n")
		d.as(robot).remove("p")
		r := d.undo(Selection{Session: "s1", Folder: "p/q"})
		if steps(r.Left) != "left p" {
			t.Fatal(r)
		}
	})
	on(t, "in a folder that was renamed later", func(t *testing.T, d *drive) {
		d.write("a", "ada\n")
		d.as(robot).move("a", "y/a")
		d.as(robot).move("y", "x")
		d.undo(Selection{Session: "s1", Folder: "x"})
		d.want("a \"ada\\n\"\n")
	})
	on(t, "a restore into a deleted folder", func(t *testing.T, d *drive) {
		seq := d.write("a/b/f", "x\n")
		d.remove("a")
		for _, path := range []string{"a/b", "a/b/f"} {
			if r, err := Restore(ctx, d, Moment{Path: path, AsOf: seq}, Options{}); api.CodeOf(err) != api.CodeNotFound {
				t.Fatal(r, err)
			}
		}
		if _, err := Restore(ctx, d, Moment{Path: "a/b", AsOf: seq, To: "c"}, Options{}); err != nil {
			t.Fatal(err)
		}
		d.want("c/\nc/f \"x\\n\"\n")
	})
	on(t, "a restore beside something", func(t *testing.T, d *drive) {
		seq := d.write("a", "1\n")
		d.write("a", "2\n")
		d.write("b", "b\n")
		for _, dry := range []bool{true, false} {
			r, err := Restore(ctx, d, Moment{Path: "a", Rev: seq, To: "b"}, Options{DryRun: dry})
			if err != nil || len(r.Done) > 0 || steps(r.Left) != "left b" {
				t.Fatal(dry, r, err)
			}
		}
	})
	on(t, "the newer of two deleted files", func(t *testing.T, d *drive) {
		d.write("d/f", "1\n")
		d.remove("d/f")
		d.write("d/f", "2\n")
		id := d.entry("d/f").ID
		d.remove("d")
		d.write("d/g", "g\n")
		r, err := Restore(ctx, d, Moment{Path: "d/f"}, Options{})
		if api.CodeOf(err) != api.CodeNotFound || !strings.Contains(err.Error(), id) {
			t.Fatal(r, err)
		}
	})
	on(t, "inputs after an undo", func(t *testing.T, d *drive) {
		d.write("in", "1\n")
		in := d.entry("in")
		if _, err := d.as(robot).Commit(ctx, api.CommitRequest{Key: api.NewKey(), Reads: []api.Read{{ID: in.ID, Rev: in.Rev}},
			Ops: []api.Op{{Kind: api.OpPut, Path: "out", Content: &api.Content{Size: 2, Inline: []byte("r\n")}}}}); err != nil {
			t.Fatal(err)
		}
		scribble := d.write("out", "oops\n")
		d.write("in", "2\n")
		d.undo(Selection{Seqs: []int64{scribble}})
		if stale, _, err := Stale(ctx, d, "", 0); err != nil || len(stale) != 1 || stale[0].Entry.Path != "out" {
			t.Fatal(stale, err)
		}
	})
}

// The same for restore.
func TestRestoreHoles(t *testing.T) {
	ctx := context.Background()
	restore := func(d *drive, m Moment) Result {
		d.Helper()
		dry, err := Restore(ctx, d, m, Options{DryRun: true})
		if err != nil {
			d.Fatal(err)
		}
		r, err := Restore(ctx, d, m, Options{})
		if err != nil || len(r.Left) > 0 || steps(dry.Done) != steps(r.Done) {
			d.Fatal(dry, r, err)
		}
		return r
	}
	on(t, "a deleted folder exactly", func(t *testing.T, d *drive) {
		d.write("d/s/a", "a\n")
		seq := d.write("d/f", "1\n")
		d.write("d/new", "n\n")
		d.write("d/s/new", "n\n")
		d.remove("d/s")
		d.remove("d")
		restore(d, Moment{Path: "d", AsOf: seq, Exact: true})
		d.want("d/\nd/f \"1\\n\"\nd/s/\nd/s/a \"a\\n\"\n")
	})
	on(t, "a deleted folder exactly, without what was taken out of it", func(t *testing.T, d *drive) {
		seq := d.write("d/f", "1\n")
		d.write("d/new", "n\n")
		id := d.entry("d/new").ID
		d.remove("d/new")
		d.remove("d")
		d.write("d/x", "x\n")
		d.back(id)
		d.move("d/new", "new")
		d.remove("d")
		restore(d, Moment{Path: "", AsOf: seq})
		d.want("d/\nd/f \"1\\n\"\nnew \"n\\n\"\n")
	})
	on(t, "in a folder that was renamed", func(t *testing.T, d *drive) {
		seq := d.write("f/x/z", "1\n")
		d.move("f/x", "f/y")
		_, err := Restore(ctx, d, Moment{Path: "f/x/z", AsOf: seq}, Options{})
		if api.CodeOf(err) != api.CodeInvalid || !strings.Contains(err.Error(), "f/y ") {
			t.Fatal(err)
		}
	})
	on(t, "in another folder of the same name", func(t *testing.T, d *drive) {
		seq := d.write("f/x/z", "1\n")
		d.move("f/x", "f/y")
		d.write("f/x/new", "n\n")
		restore(d, Moment{Path: "f/x/z", AsOf: seq})
		d.want("f/\nf/x/\nf/x/new \"n\\n\"\nf/x/z \"1\\n\"\nf/y/\n")
	})
	on(t, "what was added elsewhere to a folder in it, exactly", func(t *testing.T, d *drive) {
		seq := d.write("x/z/f", "1\n")
		d.move("x/z", "w/z")
		d.write("w/z/new", "n\n")
		d.remove("w")
		restore(d, Moment{Path: "x", AsOf: seq, Exact: true})
		d.want("x/\nx/z/\nx/z/f \"1\\n\"\n")
	})
	on(t, "a folder that another took the place of", func(t *testing.T, d *drive) {
		seq := d.write("i/docs/f", "1\n")
		d.write("i/new/x", "x\n")
		d.move("i/docs/f", "i/new/f")
		d.remove("i/docs")
		d.move("i/new", "i/docs")
		restore(d, Moment{Path: "i", AsOf: seq, Exact: true})
		d.want("i/\ni/docs/\ni/docs/f \"1\\n\"\n")
	})
	on(t, "a folder that came back since, exactly", func(t *testing.T, d *drive) {
		d.write("i/a", "a\n")
		d.write("i/s/f", "1\n")
		id := d.entry("i/s").ID
		seq := d.remove("i/s")
		d.back(id)
		restore(d, Moment{Path: "i", AsOf: seq, Exact: true})
		d.want("i/\ni/a \"a\\n\"\n")
	})
	on(t, "long names that were swapped", func(t *testing.T, d *drive) {
		a, b := strings.Repeat("a", 250), strings.Repeat("b", 250)
		d.write(a, "a\n")
		seq := d.write(b, "b\n")
		d.move(a, "x")
		d.move(b, a)
		d.move("x", b)
		restore(d, Moment{AsOf: seq})
		d.want(a + " \"a\\n\"\n" + b + " \"b\\n\"\n")
	})
	on(t, "a moment that is not there yet", func(t *testing.T, d *drive) {
		seq := d.write("a", "a\n")
		if _, err := Restore(ctx, d, Moment{Path: "a", AsOf: seq + 1}, Options{}); api.CodeOf(err) != api.CodeNotFound {
			t.Fatal(err)
		}
	})
	on(t, "nothing by that session", func(t *testing.T, d *drive) {
		d.write("a", "a\n")
		if _, err := Undo(ctx, d, Selection{Session: "typo"}, Options{}); api.CodeOf(err) != api.CodeNotFound {
			t.Fatal(err)
		}
	})
	on(t, "what a restore did", func(t *testing.T, d *drive) {
		d.write("a", "a\n")
		id := d.entry("a").ID
		d.remove("a")
		d.back(id)
		diffs, err := DiffCommit(ctx, d, d.entry("a").Rev)
		if err != nil || len(diffs) != 1 || diffs[0].Summary != "Brought back from the trash." {
			t.Fatal(diffs, err)
		}
	})
	on(t, "a failure after a part", func(t *testing.T, d *drive) {
		var ops []api.Op
		for i := range api.MaxOps + 5 {
			ops = append(ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("f%05d", i), Content: &api.Content{Size: 1, Inline: []byte("x")}})
		}
		d.as(robot).commit(ops[:api.MaxOps]...)
		d.as(robot).commit(ops[api.MaxOps:]...)
		r, err := Undo(ctx, &failsAfter{d.Drive, 1}, Selection{Session: "s1"}, Options{Deletes: api.GuardMeant})
		if err == nil || len(r.Commits) != 1 || len(r.Done) != api.MaxOps {
			t.Fatal(len(r.Commits), len(r.Done), err)
		}
	})
}

// failsAfter lets some commits through.
type failsAfter struct {
	api.Drive
	left int
}

func (f *failsAfter) Commit(ctx context.Context, r api.CommitRequest) (api.CommitResult, error) {
	if f.left--; f.left < 0 {
		return api.CommitResult{}, api.Errorf(api.CodeUnavailable, "The server is not there.")
	}
	return f.Drive.Commit(ctx, r)
}

// Someone who sees one folder cannot tell what was moved out of it from what was deleted.
func TestUndoInOneFolder(t *testing.T) {
	session := Selection{Session: "s1"}
	for _, c := range []struct {
		name      string
		prefix    string
		selection Selection
		change    func(d *drive)
		want      string
		left      string
	}{
		{"moved in", "x", Selection{User: bob.User}, func(d *drive) {
			d.write("x/z/a", "a\n")
			d.move("x/z", "y")
			d.as(bob).move("y/a", "x/b")
		}, "x/\nx/b \"a\\n\"\ny/\n", "left x/b"},
		{"moved out", "x", session, func(d *drive) {
			d.write("x/a", "1\n")
			d.as(robot).write("x/a", "2\n")
			d.as(bob).move("x/a", "y/a")
		}, "x/\ny/\ny/a \"2\\n\"\n", "left x/a"},
		{"moved out by the agent", "x", session, func(d *drive) {
			d.write("x/z/a", "1\n")
			d.as(robot).move("x/z", "y")
		}, "x/\ny/\ny/a \"1\\n\"\n", "left x/z"},
		{"deleted", "x", session, func(d *drive) {
			d.write("x/a", "1\n")
			d.write("x/b", "1\n")
			d.as(robot).write("x/a", "2\n")
			d.as(bob).remove("x/a")
			d.as(robot).remove("x/b")
		}, "x/\nx/b \"1\\n\"\n", ""},
		{"a folder in it", "a/b", session, func(d *drive) {
			d.write("a/b/d/f", "x\n")
			d.as(robot).move("a/b/d/f", "a/b/f")
			d.as(robot).remove("a/b/d")
		}, "a/\na/b/\na/b/d/\na/b/d/f \"x\\n\"\n", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			mem := apitest.NewMem("test")
			open := func(a api.Actor) api.Drive { return mem.Open(apitest.Grant{Actor: a}) }
			d := &drive{t, open, open(ada)}
			c.change(d)
			inside := mem.Open(apitest.Grant{Actor: ada, Prefix: c.prefix})
			dry, err := Undo(t.Context(), inside, c.selection, Options{DryRun: true})
			if err != nil {
				t.Fatal(err)
			}
			r, err := Undo(t.Context(), inside, c.selection, Options{})
			if err != nil || steps(r.Left) != c.left || fmt.Sprint(dry.Done, dry.Left) != fmt.Sprint(r.Done, r.Left) {
				t.Fatalf("%v\ndry  %v %v\nreal %v %v", err, dry.Done, dry.Left, r.Done, r.Left)
			}
			d.want(c.want)
		})
	}
}

// forgetful is a drive where one version of a file was removed for good.
type forgetful struct {
	api.Drive
	id  string
	rev int64
}

func (f forgetful) lost() error {
	return api.Errorf(api.CodeNotFound, "That version is not here any more.")
}

func (f forgetful) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	if id == f.id && rev == f.rev {
		return api.Manifest{}, f.lost()
	}
	return f.Drive.Manifest(ctx, id, rev)
}

func (f forgetful) Commit(ctx context.Context, r api.CommitRequest) (api.CommitResult, error) {
	for i, op := range r.Ops {
		if op.ID == f.id && op.RestoreRev == f.rev {
			err := f.lost().(*api.Error)
			err.Op = i
			return api.CommitResult{}, err
		}
	}
	return f.Drive.Commit(ctx, r)
}

func TestAVersionThatIsGoneForGood(t *testing.T) {
	ctx := context.Background()
	on(t, "a file", func(t *testing.T, d *drive) {
		d.write("a.txt", lines(1, 20))
		lost := d.entry("a.txt")
		d.write("b.txt", "b\n")
		d.as(robot).write("a.txt", lines(1, 20, "2", "agent"))
		d.as(robot).write("b.txt", "agent\n")
		agents := d.entry("a.txt").Rev
		f := forgetful{d.Drive, lost.ID, lost.Rev}

		r, err := Undo(ctx, f, Selection{Session: "s1"}, Options{})
		if err != nil || steps(r.Done) != "reverted b.txt" || steps(r.Left) != "left a.txt" || !strings.Contains(r.Left[0].Text, "not here any more") {
			t.Fatal(r, err)
		}
		d.want(fmt.Sprintf("a.txt %q\nb.txt \"b\\n\"\n", lines(1, 20, "2", "agent")))
		if r, err := Restore(ctx, f, Moment{Path: "a.txt", Rev: lost.Rev}, Options{}); err != nil || len(r.Done) > 0 || steps(r.Left) != "left a.txt" {
			t.Fatal(r, err)
		}
		if all, err := DiffCommit(ctx, f, lost.Rev); err != nil || all[0].Summary != "This version is gone for good." {
			t.Fatal(all, err)
		}
		if _, err := DiffLast(ctx, f, lost.ID); api.CodeOf(err) != api.CodeNotFound || !strings.Contains(err.Error(), fmt.Sprint("version ", lost.Rev)) {
			t.Fatal(err)
		}

		// With a later edit by someone else there is nothing left to merge with.
		d.write("a.txt", lines(1, 20, "2", "agent", "18", "bob"))
		r, err = Undo(ctx, f, Selection{Seqs: []int64{agents}}, Options{})
		if err != nil || len(r.Done) > 0 || steps(r.Left) != "left a.txt" {
			t.Fatal(r, err)
		}
	})
}
