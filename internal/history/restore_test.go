package history

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestRestore(t *testing.T)               { restores(t, newDrive) }
func TestRestoreOnTheRealStore(t *testing.T) { restores(t, realDrives(t)) }

func restores(t *testing.T, newDrive func(*testing.T) *drive) {
	ctx := context.Background()
	const start = "d/\nd/a.md \"1\\n\"\nd/s/\nd/s/b.md \"1\\n\"\nz.md \"1\\n\"\n"
	setup := func(t *testing.T) (*drive, int64) {
		d := newDrive(t)
		d.write("d/a.md", "1\n")
		d.write("d/s/b.md", "1\n")
		return d, d.write("z.md", "1\n")
	}
	for _, c := range []struct {
		name   string
		change func(d *drive)
		ask    func(d *drive, seq int64) Moment
		want   string
		left   int
		code   api.Code
	}{
		{"an earlier version", func(d *drive) { d.write("d/a.md", "2\n") }, func(*drive, int64) Moment { return Moment{Path: "d/a.md", Rev: 1} }, start, 0, ""},
		{"an earlier version of a renamed file stays there", func(d *drive) { d.write("d/a.md", "2\n"); d.move("d/a.md", "c.md") }, func(*drive, int64) Moment { return Moment{Path: "c.md", Rev: 1} },
			"c.md \"1\\n\"\nd/\nd/s/\nd/s/b.md \"1\\n\"\nz.md \"1\\n\"\n", 0, ""},
		{"beside the current one", func(d *drive) { d.write("z.md", "2\n") }, func(_ *drive, seq int64) Moment { return Moment{Path: "z.md", Rev: seq, To: "old/z.md"} },
			"d/\nd/a.md \"1\\n\"\nd/s/\nd/s/b.md \"1\\n\"\nold/\nold/z.md \"1\\n\"\nz.md \"2\\n\"\n", 0, ""},
		{"onto something", func(d *drive) { d.write("z.md", "2\n"); d.write("d/a.md", "3\n") }, func(_ *drive, seq int64) Moment { return Moment{Path: "z.md", Rev: seq, To: "d/a.md"} },
			"d/\nd/a.md \"3\\n\"\nd/s/\nd/s/b.md \"1\\n\"\nz.md \"2\\n\"\n", 1, ""},
		{"a deleted file", func(d *drive) { d.write("z.md", "2\n"); d.remove("z.md") }, func(*drive, int64) Moment { return Moment{Path: "z.md"} },
			"d/\nd/a.md \"1\\n\"\nd/s/\nd/s/b.md \"1\\n\"\nz.md \"2\\n\"\n", 0, ""},
		{"an earlier version of a deleted file", func(d *drive) { d.write("z.md", "2\n"); d.remove("z.md") }, func(_ *drive, seq int64) Moment { return Moment{Path: "z.md", Rev: seq} }, start, 0, ""},
		{"a deleted folder", func(d *drive) { d.remove("d") }, func(*drive, int64) Moment { return Moment{Path: "d"} }, start, 0, ""},
		{"a deleted folder elsewhere", func(d *drive) { d.remove("d/s") }, func(*drive, int64) Moment { return Moment{Path: "d/s", To: "t"} },
			"d/\nd/a.md \"1\\n\"\nt/\nt/b.md \"1\\n\"\nz.md \"1\\n\"\n", 0, ""},
		{"a file in a deleted folder", func(d *drive) { d.remove("d") }, func(*drive, int64) Moment { return Moment{Path: "d/a.md"} }, "z.md \"1\\n\"\n", 0, api.CodeNotFound},
		{"a file deleted before its folder", func(d *drive) { d.remove("d/a.md"); d.remove("d") }, func(*drive, int64) Moment { return Moment{Path: "d/a.md"} }, "z.md \"1\\n\"\n", 0, api.CodeNotFound},
		{"a file whose folder was made again", func(d *drive) { d.remove("d/a.md"); d.remove("d"); d.write("d/n.md", "2\n") }, func(*drive, int64) Moment { return Moment{Path: "d/a.md"} },
			"d/\nd/a.md \"1\\n\"\nd/n.md \"2\\n\"\nz.md \"1\\n\"\n", 0, ""},
		{"its place is taken", func(d *drive) { d.remove("z.md"); d.write("z.md", "2\n") }, func(*drive, int64) Moment { return Moment{Path: "z.md"} }, "d/\nd/a.md \"1\\n\"\nd/s/\nd/s/b.md \"1\\n\"\nz.md \"2\\n\"\n", 0, api.CodeInvalid},
		{"nothing there", func(d *drive) {}, func(*drive, int64) Moment { return Moment{Path: "q.md"} }, start, 0, api.CodeNotFound},
		{"no such version", func(d *drive) {}, func(*drive, int64) Moment { return Moment{Path: "z.md", Rev: 1} }, start, 0, api.CodeNotFound},
		{"a copy of a folder as of the last commit", func(d *drive) {}, func(_ *drive, seq int64) Moment { return Moment{Path: "d", AsOf: seq, To: "t"} },
			"d/\nd/a.md \"1\\n\"\nd/s/\nd/s/b.md \"1\\n\"\nt/\nt/a.md \"1\\n\"\nt/s/\nt/s/b.md \"1\\n\"\nz.md \"1\\n\"\n", 0, ""},
		{"a copy of a file as of the last commit", func(d *drive) {}, func(_ *drive, seq int64) Moment { return Moment{Path: "z.md", AsOf: seq, To: "c.md"} },
			"c.md \"1\\n\"\nd/\nd/a.md \"1\\n\"\nd/s/\nd/s/b.md \"1\\n\"\nz.md \"1\\n\"\n", 0, ""},
		{"a folder at a moment", func(d *drive) {
			d.write("d/a.md", "2\n")
			d.remove("d/s")
			d.write("d/new.md", "n\n")
			d.write("z.md", "2\n")
		}, func(_ *drive, seq int64) Moment { return Moment{Path: "d", AsOf: seq} },
			"d/\nd/a.md \"1\\n\"\nd/new.md \"n\\n\"\nd/s/\nd/s/b.md \"1\\n\"\nz.md \"2\\n\"\n", 0, ""},
		{"a folder exactly", func(d *drive) {
			d.write("d/a.md", "2\n")
			d.move("d/s", "gone")
			d.write("d/t/new.md", "n\n")
			d.move("z.md", "d/z.md")
		}, func(_ *drive, seq int64) Moment { return Moment{Path: "d", AsOf: seq, Exact: true} }, start, 0, ""},
		{"the drive exactly", func(d *drive) {
			d.move("d", "e")
			d.remove("e")
			d.write("d", "a file\n")
			d.move("z.md", "y.md")
			d.write("z.md", "2\n")
		}, func(_ *drive, seq int64) Moment { return Moment{AsOf: seq, Exact: true} }, start, 0, ""},
		{"a folder as it was, elsewhere", func(d *drive) { d.write("d/a.md", "2\n"); d.remove("d/s") }, func(_ *drive, seq int64) Moment { return Moment{Path: "d", AsOf: seq, To: "was"} },
			"d/\nd/a.md \"2\\n\"\nwas/\nwas/a.md \"1\\n\"\nwas/s/\nwas/s/b.md \"1\\n\"\nz.md \"1\\n\"\n", 0, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, seq := setup(t)
			c.change(d)
			before := d.tree()
			dry, err := Restore(ctx, d, c.ask(d, seq), Options{DryRun: true})
			if got := d.tree(); got != before {
				t.Fatalf("a dry run changed it to\n%s", got)
			}
			result, err2 := Restore(ctx, d, c.ask(d, seq), Options{})
			if (c.code == "") != (err2 == nil) || c.code != "" && api.CodeOf(err2) != c.code {
				t.Fatalf("got error %v, want %q", err2, c.code)
			}
			if api.CodeOf(err) != api.CodeOf(err2) {
				t.Fatalf("the dry run said %v, then %v", err, err2)
			}
			d.want(c.want)
			if len(result.Left) != c.left {
				t.Fatalf("left %v", result.Left)
			}
			if c.left == 0 && len(dry.Done) != len(result.Done) {
				t.Fatalf("the dry run said %v, then %v", dry.Done, result.Done)
			}
			if len(result.Commits) > 0 {
				d.undo(Selection{Seqs: result.Commits})
				d.want(before)
			}
		})
	}
}

func TestAt(t *testing.T) {
	ctx := context.Background()
	d := newDrive(t)
	if seq, err := At(ctx, d, time.Now()); seq != 0 || err != nil {
		t.Fatal(seq, err)
	}
	var when []time.Time
	for i := range 9 {
		d.write("a.md", string(rune('a'+i)))
		time.Sleep(2 * time.Millisecond)
		when = append(when, time.Now())
		time.Sleep(2 * time.Millisecond)
	}
	for i, w := range when {
		if seq, err := At(ctx, d, w); seq != int64(i+1) || err != nil {
			t.Fatalf("at %d: %d %v", i+1, seq, err)
		}
	}
	if seq, _ := At(ctx, d, when[0].Add(-time.Hour)); seq != 0 {
		t.Fatal(seq)
	}
}

func TestInputs(t *testing.T) {
	ctx := context.Background()
	d := newDrive(t)
	d.write("in/a.md", "1\n")
	d.write("in/b.md", "1\n")
	d.write("in/c.md", "1\n")
	a, b, c := d.entry("in/a.md"), d.entry("in/b.md"), d.entry("in/c.md")
	put := func(path, text string, reads ...api.Read) {
		t.Helper()
		e, _ := d.Stat(ctx, path)
		if _, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Reads: reads, Ops: []api.Op{{Kind: api.OpPut, Path: path, Base: e.Rev, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}}}); err != nil {
			t.Fatal(err)
		}
	}
	put("out.md", "x\n", api.Read{ID: a.ID, Rev: a.Rev}, api.Read{ID: b.ID, Rev: b.Rev}, api.Read{ID: c.ID, Rev: c.Rev})
	put("alone.md", "x\n")
	states := func(want string) {
		t.Helper()
		o, err := Inputs(ctx, d, d.entry("out.md").ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, in := range o.Inputs {
			got += in.Path + " " + string(in.State) + "\n"
		}
		if got != want || o.Changed != (strings.Contains(want, "changed") || strings.Contains(want, "gone")) {
			t.Fatalf("changed %v, got\n%s\nwant\n%s", o.Changed, got, want)
		}
	}
	states("in/a.md current\nin/b.md current\nin/c.md current\n")
	if stale, _, err := Stale(ctx, d, "", 0); len(stale) != 0 || err != nil {
		t.Fatal(stale, err)
	}
	// Moving either file does not make it stale. Editing or deleting an input does.
	d.move("out.md", "out2.md")
	d.move("out2.md", "out.md")
	d.move("in/a.md", "in/a2.md")
	states("in/a2.md current\nin/b.md current\nin/c.md current\n")
	d.write("in/b.md", "2\n")
	d.remove("in/c.md")
	states("in/a2.md current\nin/b.md changed\nin/c.md gone\n")
	stale, _, err := Stale(ctx, d, "", 0)
	if err != nil || len(stale) != 1 || stale[0].Entry.Path != "out.md" {
		t.Fatal(stale, err)
	}
	// Putting the input back makes it current again.
	d.write("in/b.md", "1\n")
	states("in/a2.md current\nin/b.md current\nin/c.md gone\n")
}
