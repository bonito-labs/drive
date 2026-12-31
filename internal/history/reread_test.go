package history

import (
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// asking counts the requests that a plan makes.
type asking struct {
	api.Drive
	mu sync.Mutex
	n  map[string]int
}

func (a *asking) add(what string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.n[what]++
}

func (a *asking) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	a.add("changes")
	return a.Drive.Changes(ctx, after, limit)
}

func (a *asking) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	a.add("history")
	return a.Drive.History(ctx, opt)
}

func (a *asking) StatID(ctx context.Context, id string) (api.Entry, error) {
	a.add("stat")
	return a.Drive.StatID(ctx, id)
}

func (a *asking) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	a.add("list")
	return a.Drive.List(ctx, opt)
}

// amnesiac is a server from before snapshots, for which nothing can be kept.
type amnesiac struct{ api.Drive }

func (d amnesiac) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	page, err := d.Drive.Changes(ctx, after, limit)
	page.Snapshot = nil
	return page, err
}

// batchesOf makes an undo save so many operations at a time.
func batchesOf(t *testing.T, ops int) {
	was := batchOps
	batchOps = ops
	t.Cleanup(func() { batchOps = was })
}

func TestUndoReadsOnceForAllBatches(t *testing.T) {
	batchesOf(t, 10)
	const files = 45
	path := func(i int) string { return fmt.Sprintf("%d/%d.md", i/10, i) }
	for name, change := range map[string]func(d *drive, i int){
		"edits":   func(d *drive, i int) { d.write(path(i), "robot") },
		"deletes": func(d *drive, i int) { d.remove(path(i)) },
		"moves":   func(d *drive, i int) { d.move(path(i), path(i)+"x") },
	} {
		for _, bySeq := range []bool{false, true} {
			t.Run(fmt.Sprint(name, " ", bySeq), func(t *testing.T) {
				d := newDrive(t)
				for i := range files {
					d.write(path(i), "ada")
				}
				before, s := d.tree(), Selection{Session: robot.Session}
				for i := range files {
					change(d.as(robot), i)
					if info, _ := d.Info(t.Context()); bySeq {
						s = Selection{Seqs: append(s.Seqs, info.Seq)}
					}
				}
				a := &asking{Drive: d.Drive, n: map[string]int{}}
				r, err := Undo(t.Context(), a, s, Options{})
				if err != nil || len(r.Commits) != 5 || len(r.Done) != files || len(r.Left) != 0 {
					t.Fatal(len(r.Commits), len(r.Done), len(r.Left), err)
				}
				d.want(before)
				most := map[string]int{"history": files + 1, "changes": 4, "stat": 10, "list": 12}
				if bySeq {
					most["changes"] += files
				}
				for what, n := range a.n {
					if n > most[what] {
						t.Errorf("%d requests for %s, more than %d", n, what, most[what])
					}
				}
			})
		}
	}
}

// Whatever others do between two batches, the undo ends as if it had read
// everything again.
func TestUndoFollowsChangesBetweenBatches(t *testing.T) {
	batchesOf(t, 3)
	later := func(d *drive) *drive { return d.as(bob) }
	cases := map[string]func(d *drive){
		"nothing":            func(d *drive) {},
		"an edit":            func(d *drive) { later(d).write("w/a.md", lines(1, 9, "2", "robot", "8", "bob")) },
		"an edit in the way": func(d *drive) { later(d).write("w/a.md", lines(1, 9, "2", "bob")) },
		"a delete":           func(d *drive) { later(d).remove("w/a.md") },
		"a move":             func(d *drive) { later(d).move("w/a.md", "z.md") },
		"a folder move":      func(d *drive) { later(d).move("w", "v") },
		"a folder delete":    func(d *drive) { later(d).remove("w") },
		"a folder that comes back": func(d *drive) {
			id := d.entry("w").ID
			later(d).commit(api.Op{Kind: api.OpRestore, ID: id, Base: later(d).remove("w")})
		},
		"a taken place": func(d *drive) { later(d).write("w/old/gone.md", "bob\n") },
		"a recreated file": func(d *drive) {
			later(d).remove("w/a.md")
			later(d).write("w/a.md", "bob\n")
		},
		"a file in a new folder": func(d *drive) { later(d).write("w/new/bob.md", "bob\n") },
		"the first batch back": func(d *drive) {
			info, _ := d.Info(context.Background())
			later(d).undo(Selection{Seqs: []int64{info.Seq}})
		},
	}
	names := []string{}
	for name := range cases {
		names = append(names, name)
	}
	for i := range 50 {
		name := fmt.Sprint("random ", i)
		names = append(names, name)
		cases[name] = func(d *drive) {
			r := rand.New(rand.NewPCG(uint64(i), 5))
			for n := range 6 {
				act(r, d.as([]api.Actor{ada, bob}[r.IntN(2)]), "later", n)
			}
		}
	}
	for _, name := range names {
		for _, reviewed := range []bool{false, true} {
			t.Run(fmt.Sprint(name, " ", reviewed), func(t *testing.T) {
				type end struct {
					first, again Result
					err, err2    string
					tree         string
				}
				run := func(wrap func(api.Drive) api.Drive) (e end) {
					d := newDrive(t)
					agent := d.as(robot)
					for i := range 8 { // these go first
						d.write(fmt.Sprint(i), "ada\n")
						agent.write(fmt.Sprint(i), "robot\n")
					}
					d.write("w/a.md", lines(1, 9))
					d.write("w/old/gone.md", "old\n")
					d.write("w/b.md", "b\n")
					agent.write("w/a.md", lines(1, 9, "2", "robot"))
					agent.remove("w/old/gone.md")
					agent.move("w/b.md", "w/old/c.md")
					agent.write("w/new/x.md", "robot\n")
					s, o := Selection{Session: robot.Session}, Options{Once: !reviewed}
					if reviewed {
						plan, err := Undo(t.Context(), d, s, Options{DryRun: true, Review: new(string)})
						if err != nil {
							t.Fatal(err)
						}
						s.Seqs, o.Review = plan.Seqs, &plan.Review
					}
					var err error
					e.first, err = Undo(t.Context(), wrap(&afterCommit{Drive: d.Drive, then: func() { cases[name](d) }}), s, o)
					e.err = fmt.Sprint(err)
					e.again, err = Undo(t.Context(), wrap(d.Drive), Selection{Session: robot.Session}, Options{Once: true})
					e.err2 = fmt.Sprint(err)
					e.tree = d.tree()
					return e
				}
				kept, reread := run(func(d api.Drive) api.Drive { return d }), run(func(d api.Drive) api.Drive { return amnesiac{d} })
				if len(kept.first.Commits) == 0 {
					t.Fatal("nothing was done", kept.err)
				}
				if !reflect.DeepEqual(kept, reread) {
					t.Errorf("kept:\n%v %v\n%v %s\n%s\nread again:\n%v %v\n%v %s\n%s",
						tail(kept.first), kept.err, tail(kept.again), kept.err2, tail(kept.tree), tail(reread.first), reread.err, tail(reread.again), reread.err2, tail(reread.tree))
				}
			})
		}
	}
}

func tail(v any) string {
	text := fmt.Sprintf("%+v", v)
	return text[max(0, len(text)-1500):]
}

// No change tells of another request for the same file. The server refuses to
// delete it then, and the next plan has to know why.
func TestUndoSparesAFileRequestedBetweenBatches(t *testing.T) {
	batchesOf(t, 1)
	d := newDrive(t)
	d.as(robot).write("a.md", "robot\n")
	d.as(robot).write("w/new.md", "same\n")
	drive := &afterCommit{Drive: d.Drive, then: func() {
		d.as(bob).commit(api.Op{Kind: api.OpPut, Path: "w/new.md", Content: &api.Content{Size: 5, Inline: []byte("same\n")}})
	}}
	r, err := Undo(t.Context(), drive, Selection{Session: robot.Session}, Options{})
	if api.CodeOf(err) != api.CodeStale || !strings.Contains(fmt.Sprint(err), "Another save also requested this file") || len(r.Commits) != 1 || len(r.Done) != 1 {
		t.Fatal(len(r.Commits), len(r.Done), err)
	}
	d.entry("w/new.md")
}

// Once the drive was asked for its state, every answer is the one it would give.
func TestWhatWasReadStaysCurrent(t *testing.T) {
	open := map[string]func(*testing.T) *drive{"memory": newDrive, "store": realDrives(t)}
	for name, days := range map[string]int{"memory": 40, "store": 4} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			for day := range days {
				d := open[name](t)
				for _, by := range []*drive{d.as(robot), d.as(bob)} { // both ask for the same file
					by.commit(api.Op{Kind: api.OpPut, Path: "f1.md", Content: &api.Content{Size: 5, Inline: []byte("same\n")}})
				}
				kept := &reread{Drive: d.Drive}
				same := func(what string, ask func(api.Drive) (any, error)) {
					t.Helper()
					got, err := ask(kept)
					want, wantErr := ask(d.Drive)
					if fmt.Sprint(err) != fmt.Sprint(wantErr) || !reflect.DeepEqual(got, want) {
						t.Fatalf("day %d, %s:\n%+v %v\nnot\n%+v %v", day, what, got, err, want, wantErr)
					}
				}
				r := rand.New(rand.NewPCG(uint64(day), 9))
				for n := range 25 {
					for range r.IntN(4) {
						act(r, d.as([]api.Actor{ada, robot, bob}[r.IntN(3)]), "line", n)
					}
					info, err := kept.Info(ctx)
					if err != nil {
						t.Fatal(err)
					}
					all := map[string]api.Entry{}
					for seq := range info.Seq {
						same("a commit", func(d api.Drive) (any, error) {
							page, err := d.Changes(ctx, seq, 1)
							for _, c := range page.Changes {
								all[c.Entry.ID] = c.Entry
							}
							return page.Changes, err
						})
					}
					folders := []string{""}
					for id := range all {
						same("a history", func(d api.Drive) (any, error) {
							return d.History(ctx, api.HistoryOptions{ID: id, ForUndo: true})
						})
						same("an entry", func(d api.Drive) (any, error) { return d.StatID(ctx, id) })
						if e, err := d.StatID(ctx, id); err == nil && e.Kind == api.Folder {
							folders = append(folders, e.Path)
						}
					}
					for _, folder := range folders {
						same("a folder", func(d api.Drive) (any, error) {
							page, err := d.List(ctx, api.ListOptions{Folder: folder})
							return page.Entries, err
						})
					}
				}
			}
		})
	}
}

// elsewhere answers Info like another drive or access once it is set.
type elsewhere struct {
	api.Drive
	info func(*api.DriveInfo)
}

func (d *elsewhere) Info(ctx context.Context) (api.DriveInfo, error) {
	info, err := d.Drive.Info(ctx)
	if d.info != nil {
		d.info(&info)
	}
	return info, err
}

func TestWhatWasReadIsForgotten(t *testing.T) {
	for name, change := range map[string]func(*api.DriveInfo){
		"another epoch": func(i *api.DriveInfo) { i.Epoch = "restored" },
		"an older seq":  func(i *api.DriveInfo) { i.Seq-- },
		"one folder":    func(i *api.DriveInfo) { i.Prefix = "w" },
	} {
		t.Run(name, func(t *testing.T) {
			d := newDrive(t)
			d.write("w/a.md", "a")
			e := d.entry("w/a.md")
			a := &asking{Drive: d.Drive, n: map[string]int{}}
			at := &elsewhere{Drive: a}
			r := &reread{Drive: at}
			read := func() {
				if _, err := r.Info(t.Context()); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if _, err := r.StatID(t.Context(), e.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
			read()
			read()
			if a.n["stat"] != 1 {
				t.Fatal("before", a.n)
			}
			at.info = change
			read()
			if a.n["stat"] < 2 {
				t.Error("after", a.n)
			}
		})
	}
}

// hurried gives one commit per page, and lets others save right after Info.
type hurried struct {
	api.Drive
	then func()
}

func (d hurried) Info(ctx context.Context) (api.DriveInfo, error) {
	info, err := d.Drive.Info(ctx)
	d.then()
	return info, err
}

func (d hurried) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	return d.Drive.Changes(ctx, after, 1)
}

// What is read next is newer than Info, so what was kept has to be as new.
func TestWhatWasReadIsAsNewAsWhatIsReadNext(t *testing.T) {
	d := newDrive(t)
	d.write("a.md", "a")
	id := d.entry("a.md").ID
	then := func() {}
	r := &reread{Drive: hurried{d.Drive, func() { then() }}}
	for _, name := range []string{"a.md", "b.md"} {
		if _, err := r.Info(t.Context()); err != nil {
			t.Fatal(err)
		}
		if e, err := r.StatID(t.Context(), id); err != nil || e.Path != name {
			t.Fatal(e.Path, err)
		}
		d.write("other.md", "other")
		then = func() { d.move("a.md", "b.md") }
	}
}
