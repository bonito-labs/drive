package history

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// afterCommit runs then once, after the first commit is saved.
type afterCommit struct {
	api.Drive
	then func()
}

func (d *afterCommit) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	result, err := d.Drive.Commit(ctx, req)
	if then := d.then; err == nil && then != nil {
		d.then = nil
		then()
	}
	return result, err
}

func TestUndoIsNotRepeatedAfterItWasTakenBack(t *testing.T) {
	for _, path := range []string{"a.md", "folder/a.md"} {
		for name, sel := range map[string]func(int64) Selection{
			"commit":  func(seq int64) Selection { return Selection{Seqs: []int64{seq}} },
			"session": func(int64) Selection { return Selection{Session: "s1"} },
		} {
			t.Run(name+" "+path, func(t *testing.T) {
				d := newDrive(t)
				d.write("keep.md", "keep")
				agent := d.as(robot)
				agent.write(path, "text")
				live := d.tree()
				info, err := d.Info(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				s := sel(info.Seq)
				blind := func(s Selection) (Result, error) {
					return Undo(t.Context(), agent, s, Options{Session: "s1", Once: true})
				}

				first, err := blind(s)
				if err != nil || len(first.Commits) != 1 {
					t.Fatal(first, err)
				}
				gone := d.tree()
				if again, err := blind(s); err != nil || len(again.Commits)+len(again.Left) != 0 {
					t.Fatal("a plain repeat", again, err)
				}
				back := d.as(bob).undo(Selection{Seqs: first.Commits})
				d.want(live)

				again, err := blind(s)
				if api.CodeOf(err) != api.CodeStale || len(again.Commits) != 0 || !strings.Contains(err.Error(), fmt.Sprint("ommit ", back.Commits[0])) {
					t.Fatal("blind repeat", again.Commits, err)
				}
				d.want(live)

				// Looking still works and says why. Confirming that plan is a new decision.
				plan, err := Undo(t.Context(), agent, s, Options{DryRun: true, Review: new(string)})
				if err != nil || len(plan.Done) == 0 || !strings.Contains(plan.Scope, "earlier undo") {
					t.Fatal("preview", plan, err)
				}
				confirmed, err := Undo(t.Context(), agent, Selection{Seqs: plan.Seqs}, Options{Review: &plan.Review})
				if err != nil {
					t.Fatal("confirmed", err)
				}
				d.want(gone)

				// So is naming the commit that brought it back.
				back = d.as(bob).undo(Selection{Seqs: confirmed.Commits})
				d.want(live)
				redone, err := blind(Selection{Seqs: back.Commits})
				if err != nil || len(redone.Commits) != 1 {
					t.Fatal("explicit", redone, err)
				}
				d.want(gone)

				// The same holds for a repeat of an undo of an undo.
				d.as(bob).undo(Selection{Seqs: redone.Commits})
				if again, err := blind(Selection{Seqs: back.Commits}); api.CodeOf(err) != api.CodeStale || len(again.Commits) != 0 {
					t.Fatal("blind repeat of an undo of an undo", again.Commits, err)
				}
				d.want(live)
			})
		}
	}
}

func TestUndoOfMoreThanBeforeIsANewRequest(t *testing.T) {
	d := newDrive(t)
	first, second := d.write("a.md", "a"), d.write("b.md", "b")
	d.undo(Selection{Seqs: d.undo(Selection{Seqs: []int64{first}}).Commits})
	if _, err := Undo(t.Context(), d, Selection{Seqs: []int64{first, second}}, Options{Once: true}); err != nil {
		t.Fatal(err)
	}
	d.want("")
}

func TestUndoKeepsItsOriginalSelectionAcrossBatches(t *testing.T) {
	for _, s := range []Selection{{User: robot.User, Label: robot.Label}, {Session: robot.Session}} {
		t.Run(s.describe(), func(t *testing.T) {
			d := newDrive(t)
			agent := d.as(robot)
			var ops []api.Op
			for i := range api.MaxOps {
				ops = append(ops, api.Op{Kind: api.OpMkdir, Path: fmt.Sprintf("part-%04d", i)})
			}
			first := agent.commit(ops...)
			last := agent.write("last.txt", "original")
			drive := &afterCommit{Drive: d, then: func() { agent.write("new.md", "keep") }}
			result, err := Undo(t.Context(), drive, s, Options{Once: true})
			if err != nil || len(result.Commits) != 2 || len(result.Done) != api.MaxOps+1 || !slices.Equal(result.Seqs, []int64{first, last}) {
				t.Fatal(result.Seqs, result.Commits, len(result.Done), err)
			}
			d.want("new.md \"keep\"\n")
		})
	}
}

func TestRepeatingAnUndoAfterAnotherSaveDuringCommit(t *testing.T) {
	d := newDrive(t)
	agent := d.as(robot)
	agent.write("a.md", "first")
	s := Selection{Session: robot.Session}
	during := &racing{d.Drive, func() { agent.write("b.md", "later") }}
	first, err := Undo(t.Context(), during, s, Options{Once: true})
	if err != nil || len(first.Commits) != 1 {
		t.Fatal(first, err)
	}
	d.as(bob).undo(Selection{Seqs: first.Commits})
	live := d.tree()
	again, err := Undo(t.Context(), d, s, Options{Once: true})
	if api.CodeOf(err) != api.CodeStale || len(again.Commits) != 0 {
		t.Fatal("repeat", again.Commits, err)
	}
	d.want(live)
}

func TestUndoStopsWhenItsFirstBatchIsTakenBack(t *testing.T) {
	d := newDrive(t)
	var ops []api.Op
	for i := range api.MaxOps + 1 {
		ops = append(ops, api.Op{Kind: api.OpMkdir, Path: fmt.Sprintf("part-%04d", i)})
	}
	var seqs []int64
	for _, batch := range [][]api.Op{ops[:api.MaxOps], ops[api.MaxOps:]} {
		result, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: batch})
		if err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, result.Seq)
	}
	live := d.tree()
	drive := &afterCommit{Drive: d}
	drive.then = func() { d.as(bob).undo(Selection{Seqs: []int64{3}}) }
	result, err := Undo(t.Context(), drive, Selection{Seqs: seqs}, Options{})
	if api.CodeOf(err) != api.CodeStale || fmt.Sprint(result.Commits) != "[3]" || len(result.Done) != api.MaxOps {
		t.Fatal(result.Commits, len(result.Done), err)
	}
	// Undoing commit 4 alone would miss the second batch.
	if msg := err.Error(); !strings.Contains(msg, "Preview the original selection") || strings.Contains(msg, "undo commit 4") {
		t.Errorf("misleading recovery advice: %s", msg)
	}
	d.want(live)
}

func TestUndoLeavesAFolderBroughtBackFromTheTrash(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *drive{"memory": newDrive, "store": realDrives(t)} {
		t.Run(name, func(t *testing.T) {
			d := open(t)
			s := Selection{Seqs: []int64{d.write("folder/a.md", "text")}}
			live, id := d.tree(), d.entry("folder").ID
			first := d.undo(s)
			back := d.as(bob).commit(api.Op{Kind: api.OpRestore, ID: id, Base: first.Commits[0]})
			d.want(live)
			if again, err := Undo(t.Context(), d, s, Options{Once: true}); api.CodeOf(err) != api.CodeStale || len(again.Commits) != 0 {
				t.Fatal("blind repeat", again, err)
			}
			d.want(live)
			d.undo(Selection{Seqs: []int64{s.Seqs[0], back}})
			d.want("")
		})
	}
}

func TestUndoInsideARestoredFolder(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *drive{"memory": newDrive, "store": realDrives(t)} {
		t.Run(name, func(t *testing.T) {
			d := open(t)
			s := Selection{Seqs: []int64{d.write("outer/inner/a.md", "text")}}
			id := d.entry("outer").ID
			first := d.undo(s)
			d.as(bob).commit(api.Op{Kind: api.OpRestore, ID: id, Base: first.Commits[0]})
			s.Folder = "outer/inner"
			live := d.tree()
			again, err := Undo(t.Context(), d, s, Options{Once: true})
			if api.CodeOf(err) != api.CodeStale || len(again.Commits) != 0 {
				t.Fatal("blind repeat in a child folder", again, err)
			}
			d.want(live)
		})
	}
}

func TestUndoOfNewWorkInARestoredFolder(t *testing.T) {
	d := newDrive(t)
	agent := d.as(robot)
	agent.write("outer/old/a.md", "a")
	id := d.entry("outer").ID
	s := Selection{Session: robot.Session}
	first := d.undo(s)
	d.as(bob).commit(api.Op{Kind: api.OpRestore, ID: id, Base: first.Commits[0]})
	live := d.tree()
	agent.write("outer/new/b.md", "b")
	s.Folder = "outer/new"
	again, err := Undo(t.Context(), d, s, Options{Once: true})
	if err != nil || len(again.Commits) != 1 {
		t.Fatal("unrelated save", again, err)
	}
	d.want(live)
}

// A session holds its own undos too, so a later request selects more commits
// than the earlier one did.
func TestSessionUndoCountsItsOwnEarlierUndos(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *drive{"memory": newDrive, "store": realDrives(t)} {
		for _, folder := range []string{"", "b"} {
			t.Run(name+" "+folder, func(t *testing.T) {
				d := open(t)
				agent := d.as(robot)
				agent.write("a/a.md", "old a")
				agent.write("b/b.md", "old b")
				s := Selection{Session: "s1", Folder: folder}
				blind := func() (Result, error) {
					return Undo(t.Context(), agent, s, Options{Session: "s1", Once: true})
				}

				// An earlier request by the session, which is taken back.
				first := Selection{Session: "s1"}
				if folder != "" {
					first.Folder = "a"
				}
				one, err := Undo(t.Context(), agent, first, Options{Session: "s1", Once: true})
				if err != nil || len(one.Commits) != 1 {
					t.Fatal("first", one, err)
				}
				d.as(bob).undo(Selection{Seqs: one.Commits})

				// Confirm it again, or undo the other folder for the first time.
				plan, err := Undo(t.Context(), agent, s, Options{DryRun: true, Review: new(string)})
				if err != nil {
					t.Fatal("preview", err)
				}
				two, err := Undo(t.Context(), agent, Selection{Session: "s1", Folder: folder, Seqs: plan.Seqs}, Options{Session: "s1", Review: &plan.Review})
				if err != nil || len(two.Commits) != 1 {
					t.Fatal("second", two, err)
				}
				after := d.tree()
				if again, err := blind(); err != nil || len(again.Commits) != 0 {
					t.Fatal("plain repeat", again, err)
				}
				d.want(after)

				d.as(bob).undo(Selection{Seqs: two.Commits})
				live := d.tree()
				if again, err := blind(); api.CodeOf(err) != api.CodeStale || len(again.Commits) != 0 {
					t.Error("blind repeat", again.Commits, err)
				}
				d.want(live)
			})
		}
	}
}

// Undoing a person selects their later saves too, also the one that brought a
// file back.
func TestUndoOfAPersonStopsAfterTheyRestoreAFile(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *drive{"memory": newDrive, "store": realDrives(t)} {
		t.Run(name, func(t *testing.T) {
			d := open(t)
			d.as(bob).write("a.md", "a")
			d.as(bob).write("b.md", "b")
			id := d.entry("a.md").ID
			user, _, err := Person(t.Context(), d, bob.Name, nil)
			if err != nil {
				t.Fatal(err)
			}
			s := Selection{User: user}
			first := d.undo(s)
			restored := d.as(bob).commit(api.Op{Kind: api.OpRestore, ID: id, Base: first.Commits[0]})
			live := d.tree()

			again, err := Undo(t.Context(), d, s, Options{Once: true})
			if api.CodeOf(err) != api.CodeStale || len(again.Commits) != 0 || !strings.Contains(err.Error(), fmt.Sprint("ommit ", restored)) {
				t.Error("blind repeat", again.Commits, err)
			}
			d.want(live)
			if e := d.entry("a.md"); e.ID != id {
				t.Error("another file", e.ID)
			}

			// Naming the restore is a new decision.
			if _, err := Undo(t.Context(), d, Selection{Seqs: []int64{restored}}, Options{Once: true}); err != nil {
				t.Fatal("explicit", err)
			}
			d.want("")
		})
	}
}
