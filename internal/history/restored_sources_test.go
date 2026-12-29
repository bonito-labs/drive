package history

import (
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestRestoredSources(t *testing.T) {
	for backend, open := range map[string]func(*testing.T) *drive{"memory": newDrive, "store": realDrives(t)} {
		for _, test := range []struct {
			name  string
			delta time.Duration
			exec  bool
		}{{"time", time.Nanosecond, false}, {"mode", 0, true}, {"tie", 0, false}} {
			t.Run(backend+"/"+test.name, func(t *testing.T) {
				d := open(t)
				d.write("private/source", "one")
				d.as(robot).made("draft", "A", "private/source")
				first := d.entry("draft")
				const path = "reports/out"
				d.move("draft", path)
				if test.name == "tie" {
					// The first writer is on another page. A single match on
					// the first page does not prove the writer is unique.
					for range writerPage / 2 {
						d.move(path, "draft")
						d.move("draft", path)
					}
				}
				d.write("private/source", "two")
				d.write(path, "B")
				when := first.ModTime.Add(test.delta)
				d.commit(api.Op{Kind: api.OpPut, Path: path, Base: d.entry(path).Rev, Exec: test.exec, ModTime: &when,
					Content: &api.Content{Size: 1, Inline: []byte("A")}})
				second := d.entry(path)
				ctx := t.Context()
				check := func(want api.Entry, unknown bool) {
					t.Helper()
					e := d.entry(path)
					changed := !unknown && want.Rev == first.Rev
					checkOrigin := func(o Origin, err error) {
						t.Helper()
						if err != nil || o.Incomplete != unknown || o.Changed != changed || o.Entry.Rev != want.Rev {
							t.Fatalf("want rev %d incomplete=%t changed=%t, got %+v: %v", want.Rev, unknown, changed, o, err)
						}
						if unknown {
							if o.Commit.Seq != 0 || o.Entry.Actor != (api.Actor{}) || len(o.Inputs) != 0 {
								t.Fatal("guessed a writer or input", o)
							}
						} else if o.Commit.Seq != want.Rev || o.Commit.Actor != want.Actor || changed && (len(o.Inputs) != 1 || o.Inputs[0].Rev != 1) {
							t.Fatal("wrong writer or source", o)
						}
					}
					c := &counted{Drive: d}
					checkOrigin(Inputs(ctx, c, e.ID, 0))
					for _, all := range []bool{false, true} {
						o, hidden, err := StaleFile(ctx, c, e, all)
						checkOrigin(o, err)
						if hidden != 0 || o.Entry.Path != path {
							t.Fatal(o, hidden)
						}
						r, err := StaleWith(ctx, c, StaleOptions{Folder: "reports", All: all})
						if err != nil || r.More || r.Checked != changed || len(r.Outputs) > 1 || len(r.Unresolved) > 1 ||
							(len(r.Outputs) == 1) != changed || (len(r.Unresolved) == 1) != unknown {
							t.Fatalf("folder: %+v %v", r, err)
						}
						if changed {
							checkOrigin(r.Outputs[0], nil)
						}
						if unknown && (r.Unresolved[0].Path != path || len(c.commits) != 0) {
							t.Fatal(r.Unresolved, c.commits)
						}
					}
				}
				check(second, false)
				for _, target := range []api.Entry{first, second} {
					restore := func(base int64) {
						t.Helper()
						d.commit(api.Op{Kind: api.OpRestore, ID: first.ID, Base: base, RestoreRev: target.Rev})
						if test.name == "tie" {
							check(d.entry(path), true)
						} else {
							check(target, false)
						}
					}
					restore(d.remove(path))
					restore(d.write(path, "C"))
					o, err := Inputs(ctx, d, first.ID, target.Rev)
					if err != nil || o.Incomplete || o.Commit.Seq != target.Rev {
						t.Fatal(o, err)
					}
				}
				if test.exec {
					// Restore the non-executable version and set the bit
					// again in the same commit, keeping the bytes throughout.
					base := d.entry(path).Rev
					d.commit(api.Op{Kind: api.OpRestore, ID: first.ID, Base: base, RestoreRev: first.Rev},
						api.Op{Kind: api.OpPut, ID: first.ID, Base: base, Exec: true, Content: &api.Content{Size: 1, Inline: []byte("A")}})
					check(first, false)
				}
			})
		}
	}
}

// The selected mode change follows an earlier restore. Several old versions
// have identical metadata, but they all lead to the same content writer.
func TestRestoredModeAfterRestore(t *testing.T) {
	for backend, open := range map[string]func(*testing.T) *drive{"memory": newDrive, "store": realDrives(t)} {
		t.Run(backend, func(t *testing.T) {
			d := open(t)
			d.write("source", "1")
			d.as(robot).made("out", "A", "source")
			writer := d.entry("out")
			restore := func(rev int64) {
				d.commit(api.Op{Kind: api.OpRestore, ID: writer.ID, Base: d.remove("out"), RestoreRev: rev})
			}
			restore(writer.Rev)
			mode := func(exec bool) {
				d.commit(api.Op{Kind: api.OpPut, ID: writer.ID, Base: d.entry("out").Rev, Exec: exec,
					Content: &api.Content{Size: 1, Inline: []byte("A")}})
			}
			mode(true)
			target := d.entry("out")
			for range 12 {
				d.move("out", "away")
				d.move("away", "out")
			}
			d.write("source", "2")
			d.write("out", "B")
			// This transient version of A was never selectable.
			base := d.entry("out").Rev
			d.commit(api.Op{Kind: api.OpPut, ID: writer.ID, Base: base, Exec: true, ModTime: &target.ModTime, Content: &api.Content{Size: 1, Inline: []byte("A")}},
				api.Op{Kind: api.OpPut, ID: writer.ID, Base: base, Content: &api.Content{Size: 1, Inline: []byte("C")}})
			restore(target.Rev)
			mode(false)
			d.move("out", "reports/result")
			w := &writerPages{Drive: d}
			o, err := Inputs(t.Context(), w, writer.ID, 0)
			if err != nil || o.Incomplete || o.Entry != writer || !o.Changed || len(w.sizes) != 2 {
				t.Fatalf("pages %v, %+v %v", w.sizes, o, err)
			}
		})
	}
}

func TestRestoredSourcesWithLimitedHistory(t *testing.T) {
	mem := apitest.NewMem("test")
	d := &drive{T: t, Drive: mem.Open(apitest.Grant{Actor: ada})}
	d.write("reports/source", "1")
	d.made("reports/out", "A", "reports/source")
	first := d.entry("reports/out")
	reader := mem.Open(apitest.Grant{Actor: bob, Prefix: "reports", ReadOnly: true})
	// A move back appears as a restore. The reader cannot see a different
	// writer producing identical bytes while the file was outside the folder.
	d.move(first.Path, "private/out")
	base := d.write("private/out", "B")
	d.commit(api.Op{Kind: api.OpPut, ID: first.ID, Base: base, ModTime: &first.ModTime,
		Content: &api.Content{Size: 1, Inline: []byte("A")}})
	d.move("private/out", first.Path)
	d.write("reports/source", "2")
	c := &counted{Drive: reader}
	o, err := Inputs(t.Context(), c, first.ID, 0)
	if err != nil || !o.Incomplete || len(c.commits) != 0 {
		t.Fatalf("writer %d, commits %v, err %v", o.Commit.Seq, c.commits, err)
	}
	if stale, more, err := Stale(t.Context(), c, "reports", 0); err != nil || !more || len(stale) != 0 {
		t.Fatal(stale, more, err)
	}
}

func TestRestoreAndModeAfterRewrite(t *testing.T) {
	for backend, open := range map[string]func(*testing.T) *drive{"memory": newDrive, "store": realDrives(t)} {
		for _, folder := range []string{"reports", "stage"} {
			t.Run(backend+"/"+folder, func(t *testing.T) {
				d := open(t)
				d.write("input", "1")
				d.as(robot).made(folder+"/sub/out", "A", "input")
				writer := d.entry(folder + "/sub/out")
				d.write("input", "2")
				base := d.write(writer.Path, "B")
				ops := []api.Op{{Kind: api.OpRestore, ID: writer.ID, Base: base, RestoreRev: writer.Rev}}
				// A rename between the two operations puts the restore
				// outside the folder's filtered history page.
				if folder == "stage" {
					parent := d.entry("stage")
					ops = append(ops, api.Op{Kind: api.OpMove, ID: parent.ID, Base: parent.Rev, To: "reports"})
				}
				ops = append(ops, api.Op{Kind: api.OpPut, ID: writer.ID, Base: base, Exec: true,
					Content: &api.Content{Size: 1, Inline: []byte("A")}})
				d.commit(ops...)
				o, err := Inputs(t.Context(), d, writer.ID, 0)
				if err != nil || o.Commit.Seq != writer.Rev || !o.Changed {
					t.Errorf("file: rev=%d changed=%t err=%v", o.Commit.Seq, o.Changed, err)
				}
				r, err := StaleWith(t.Context(), d, StaleOptions{Folder: "reports/sub", All: true})
				if err != nil || r.More || len(r.Outputs) != 1 || r.Outputs[0].Entry.Rev != writer.Rev {
					t.Errorf("folder: %+v, err=%v", r, err)
				}
			})
		}
	}
}
