package history

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// Keep commits on separate pages so an unnecessary predecessor costs a call.
type stalePages struct {
	api.Drive
	pages  int
	failAt int
}

func (d *stalePages) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	if opt.ID != "" {
		return api.ChangePage{}, fmt.Errorf("unexpected per-file history for %s", opt.ID)
	}
	d.pages++
	if d.pages == d.failAt {
		return api.ChangePage{}, context.Canceled
	}
	opt.Limit = 1
	return d.Drive.History(ctx, opt)
}

func TestStaleModeOnlyPuts(t *testing.T) {
	for name, makeDrive := range map[string]func(*testing.T) *drive{"memory": newDrive, "store": realDrives(t)} {
		t.Run(name, func(t *testing.T) {
			d := makeDrive(t)
			d.write("input", "one")
			d.as(robot).made("bin/run", "A", "input")
			original := d.entry("bin/run")
			d.write("input", "two")
			put := func(text string, exec bool) api.Op {
				return api.Op{Kind: api.OpPut, Path: original.Path, Base: d.entry(original.Path).Rev, Exec: exec,
					Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}
			}
			check := func(pages int, changed bool) {
				t.Helper()
				feed := &stalePages{Drive: d}
				r, err := StaleWith(t.Context(), feed, StaleOptions{Folder: "bin", All: true})
				if err != nil || r.More || feed.pages != pages {
					t.Fatalf("%d pages, want %d, more=%t: %v", feed.pages, pages, r.More, err)
				}
				if changed {
					if len(r.Outputs) != 1 || r.Outputs[0].Entry != original || r.Outputs[0].Commit.Seq != original.Rev {
						t.Fatalf("want original writer at %d, got %+v", original.Rev, r.Outputs)
					}
				} else if len(r.Outputs) != 0 {
					t.Fatalf("a rewrite still points to the original writer: %+v", r.Outputs)
				}
			}
			d.commit(put("A", true))
			check(2, true)
			// Rereading the changed input while clearing the bit is not a rewrite.
			d.as(robot).made(original.Path, "A", "input")
			check(3, true)
			// Different bytes within one commit start a new run even if A returns.
			d.commit(put("B", false), put("A", false))
			check(1, false)
			d.commit(put("C", true))
			check(1, false)
		})
	}
}

// The two newer batches must not use up the 2,000 individual lookups
// before the older output gets checked. Its old path is outside the feed.
func TestStaleAfterBulkPutsInRenamedFolder(t *testing.T) {
	d := realDrives(t)(t)
	d.write("input", "one")
	d.as(robot).made("old/run", "A", "input")
	var batches [][]api.Op
	for batch := range 2 {
		var ops []api.Op
		for i := range api.MaxOps {
			ops = append(ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("old/%d-%d", batch, i), Content: &api.Content{}})
		}
		base := d.commit(ops...)
		for i := range ops {
			ops[i].Base, ops[i].Exec = base, true
			ops[i].Path = fmt.Sprintf("bin/%d-%d", batch, i)
		}
		batches = append(batches, ops)
	}
	d.move("old", "bin")
	d.write("input", "two")
	opt := StaleOptions{Folder: "bin", All: true}
	check := func() {
		t.Helper()
		feed := &stalePages{Drive: d}
		r, err := StaleWith(t.Context(), feed, opt)
		if err != nil || r.More || len(r.Outputs) != 1 || r.Outputs[0].Entry != d.entry("bin/run") || feed.pages > 6 {
			t.Fatalf("%d pages, %d outputs, more=%t: %v", feed.pages, len(r.Outputs), r.More, err)
		}
	}
	check()
	for _, ops := range batches {
		d.commit(ops...)
	}
	check()
	if _, err := StaleWith(t.Context(), &stalePages{Drive: d, failAt: 4}, opt); !errors.Is(err, context.Canceled) {
		t.Fatalf("failure seeking before rename: %v", err)
	}
}

// A parent rename can leave a mode change in the folder's feed while the
// rewrite later in the same commit is only visible under another path.
func TestStaleRewriteAcrossParentRename(t *testing.T) {
	for name, makeDrive := range map[string]func(*testing.T) *drive{"memory": newDrive, "store": realDrives(t)} {
		for _, final := range []string{"B", "A"} {
			t.Run(name+"/"+final, func(t *testing.T) {
				d := makeDrive(t)
				rev := d.write("input", "one")
				base := d.write("bin/run", "A")
				parent := d.entry("bin")
				put := func(path, text string) api.Op {
					return api.Op{Kind: api.OpPut, Path: path, Base: base, Exec: true, Content: &api.Content{Size: 1, Inline: []byte(text)}}
				}
				ops := []api.Op{put("bin/run", "A"), {Kind: api.OpMove, ID: parent.ID, Base: parent.Rev, To: "stage"}, put("stage/run", "B")}
				if final == "A" {
					ops = append(ops, put("stage/run", "A"))
					ops[len(ops)-1].Exec = false
				}
				saved, err := d.as(robot).Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Reads: []api.Read{{ID: d.entry("input").ID, Rev: rev}}, Ops: ops})
				if err != nil {
					t.Fatal(err)
				}
				d.move("stage", "bin")
				d.write("input", "two")
				feed := &stalePages{Drive: d}
				r, err := StaleWith(t.Context(), feed, StaleOptions{Folder: "bin", All: true})
				if err != nil || r.More || len(r.Outputs) != 1 || r.Outputs[0].Commit.Seq != saved.Seq || r.Outputs[0].Entry != d.entry("bin/run") {
					t.Fatalf("want rewrite at %d, got %+v, err=%v", saved.Seq, r, err)
				}
			})
		}
	}
}
