package mcp

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// Every way to save into a file, while Ada changes or deletes it between the look
// and the save.
func TestSaveWhileTheFileIsDeleted(t *testing.T) {
	const third = "finish: matte\n\nquantity: 1400\n"
	gone := api.Op{Kind: api.OpDelete, Path: "jobs/order.txt"}
	write := func(rev int64) in {
		return in{"action": "write", "path": "jobs/order.txt", "content": sentText, "rev": rev}
	}
	edit := in{"action": "edit", "path": "jobs/order.txt", "old_text": "matte", "new_text": "foil"}
	beside := in{"action": "edit", "path": "keep.txt", "old_text": "keep", "new_text": "kept"}
	made := in{"action": "write", "path": "new.txt", "content": "new\n"}
	for _, on := range twoWriters {
		for _, how := range []struct {
			name  string
			tool  string
			item  int // which change of several is refused
			path  string
			calls func(older, current int64) in
		}{
			{"write from an older rev", "write", 0, "jobs/order.txt", func(older, _ int64) in {
				return in{"path": "jobs/order.txt", "content": sentText, "rev": older}
			}},
			{"write from the current rev", "write", 0, "jobs/order.txt", func(_, current int64) in {
				return in{"path": "jobs/order.txt", "content": bothText, "rev": current}
			}},
			{"edit", "edit", 0, "jobs/order.txt", func(int64, int64) in {
				return in{"path": "jobs/order.txt", "old_text": "matte", "new_text": "foil"}
			}},
			{"change with a write from an older rev", "change", 3, "jobs/order.txt", func(older, _ int64) in {
				return in{"changes": []in{beside, made, write(older)}}
			}},
			{"change with an edit", "change", 2, "jobs/order.txt", func(int64, int64) in {
				return in{"changes": []in{beside, edit, made}}
			}},
			{"change after a move to the same path", "change", 2, "jobs/order.txt", func(int64, int64) in {
				return in{"changes": []in{{"action": "move", "path": "keep.txt", "to": "keep.txt"}, edit, made}}
			}},
			{"change after its folder moved", "change", 2, "done/order.txt", func(int64, int64) in {
				moved := in{"action": "edit", "path": "done/order.txt", "old_text": "matte", "new_text": "foil"}
				return in{"changes": []in{{"action": "move", "path": "jobs", "to": "done"}, moved, made}}
			}},
		} {
			for _, tc := range []struct {
				name   string
				during func(t *testing.T, d api.Drive)
				left   string // at the path, or nothing there
			}{
				{"nothing", func(*testing.T, api.Drive) {}, bothText},
				{"another line", func(t *testing.T, d api.Drive) { put(t, d, "jobs/order.txt", third) }, "finish: foil\n\nquantity: 1400\n"},
				{"deleted", func(t *testing.T, d api.Drive) { commit(t, d, gone) }, ""},
				{"changed and deleted", func(t *testing.T, d api.Drive) {
					put(t, d, "jobs/order.txt", third)
					commit(t, d, gone)
				}, ""},
			} {
				t.Run(on.name+"/"+how.name+"/"+tc.name, func(t *testing.T) {
					d, w := on.open(t)
					put(t, d, "keep.txt", "keep\n")
					older := put(t, d, "jobs/order.txt", readText)
					current := put(t, d, "jobs/order.txt", nextText)
					a := connect(t, &racing{Drive: w, before: func() { tc.during(t, d) }})
					args := how.calls(older.Rev, current.Rev)
					if tc.left != "" {
						a.ok(how.tool, args)
						want(t, content(t, d, how.path), tc.left)
						return
					}
					says := []string{"deleted"}
					if how.item != 0 {
						says = append(says, fmt.Sprintf("Nothing was changed. Change %d (", how.item))
					}
					a.refused(how.tool, args, says...)
					want(t, content(t, d, "jobs/order.txt"), "(not_found)")
					want(t, content(t, d, how.path), "(not_found)")
					want(t, content(t, d, "new.txt"), "(not_found)")
					want(t, content(t, d, "keep.txt"), "keep\n")
				})
			}
		}
	}
}

// The checks sent along stay out of the answer, and a refusal names the change
// it is about.
func TestAnswersFollowTheChangesAsked(t *testing.T) {
	for _, on := range twoWriters {
		t.Run(on.name, func(t *testing.T) {
			d, w := on.open(t)
			for _, p := range []string{"a.txt", "c.txt", "d.txt", "e.txt", "f.txt"} {
				put(t, d, p, "one\n")
			}
			older := put(t, d, "b.txt", readText)
			put(t, d, "b.txt", nextText)
			a := connect(t, w)
			changes := []in{
				{"action": "edit", "path": "a.txt", "old_text": "one", "new_text": "two"},
				{"action": "write", "path": "b.txt", "content": sentText, "rev": older.Rev},
				{"action": "move", "path": "c.txt", "to": "c2.txt"},
				{"action": "move", "path": "d.txt", "to": "d.txt"},
				{"action": "edit", "path": "e.txt", "old_text": "one", "new_text": "two"},
			}
			got := a.ok("change", in{"changes": changes})
			at := 0
			for _, line := range []string{"Edited a.txt,", "Saved b.txt,", "Moved c.txt to c2.txt,", "Moved d.txt to d.txt,", "Edited e.txt,"} {
				i := strings.Index(got[at:], line)
				if i < 0 || strings.Count(got, line) != 1 {
					t.Fatalf("%q is missing, repeated or out of order in\n%s", line, got)
				}
				at += i
			}
			want(t, strings.Count(got, "Moved "), 2)
			want(t, content(t, d, "b.txt"), bothText)

			// The third change fails, after two that are sent with a check.
			before := put(t, d, "f.txt", "one\nend\n")
			put(t, d, "f.txt", "ONE\nend\n")
			a.refused("change", in{"changes": []in{
				{"action": "edit", "path": "a.txt", "old_text": "two", "new_text": "three"},
				{"action": "edit", "path": "e.txt", "old_text": "two", "new_text": "three"},
				{"action": "write", "path": "f.txt", "content": "uno\nend\n", "rev": before.Rev},
				{"action": "edit", "path": "d.txt", "old_text": "one", "new_text": "two"},
			}}, "Nothing was changed. Change 3 (write f.txt)", "redo your change with rev")
			want(t, content(t, d, "a.txt"), "two\n")
		})
	}
}

// A person decides about what the agent asked for, once.
func TestHeldChangesShowOnlyWhatWasAsked(t *testing.T) {
	for _, tc := range []struct {
		name, tool string
		again      bool // it is the same request after someone changed another line
		args       func(rev int64) in
		ops        int
	}{
		{"edit", "edit", false, func(int64) in { return in{"path": "order.txt", "old_text": "matte", "new_text": "foil"} }, 1},
		{"write", "write", true, func(rev int64) in { return in{"path": "order.txt", "content": sentText, "rev": rev} }, 1},
		{"change", "change", true, func(rev int64) in {
			return in{"changes": []in{
				{"action": "write", "path": "order.txt", "content": sentText, "rev": rev},
				{"action": "write", "path": "new.txt", "content": "new\n"},
			}}
		}, 2},
	} {
		for _, deleted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/deleted %v", tc.name, deleted), func(t *testing.T) {
				d, w := twoWriters[1].open(t)
				file := put(t, d, "order.txt", readText)
				put(t, d, "order.txt", nextText)
				rules, err := d.Rules(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := d.SetRules(t.Context(), api.Rules{Rev: rules.Rev, Rules: []api.Rule{{ID: "ask-first"}}}); err != nil {
					t.Fatal(err)
				}
				a := connect(t, w)
				a.refused(tc.tool, tc.args(file.Rev))
				a.refused(tc.tool, tc.args(file.Rev))
				left := bothText
				if tc.again {
					put(t, d, "order.txt", strings.Replace(nextText, "900", "1400", 1))
					a.refused(tc.tool, tc.args(file.Rev))
					left = strings.Replace(bothText, "900", "1400", 1)
				}
				holds, err := d.Holds(t.Context())
				if err != nil || len(holds) != 1 {
					t.Fatalf("the person is asked %d times: %v", len(holds), err)
				}
				if deleted {
					commit(t, d, api.Op{Kind: api.OpDelete, Path: "order.txt"})
				}
				shown, err := d.Held(t.Context(), holds[0].ID)
				if err != nil {
					t.Fatal(err)
				}
				held := shown.Commits[0]
				want(t, len(held.Ops), tc.ops)
				want(t, slices.ContainsFunc(held.Ops, func(op api.Op) bool { return op.Kind != api.OpPut }), false)
				want(t, held.Stale, deleted)
				if !deleted {
					want(t, len(held.Outcomes), tc.ops)
				}
				if _, err := d.SettleHold(t.Context(), holds[0].ID, true, shown.Mark); err != nil {
					t.Fatal(err)
				}
				if deleted {
					left = "(not_found)"
				}
				want(t, content(t, d, "order.txt"), left)
				if tc.ops == 2 && deleted {
					want(t, content(t, d, "new.txt"), "(not_found)")
				}
			})
		}
	}
}

// A change may have MaxOps parts although each check takes one more. Those left
// without a check start again when their file changed.
func TestChecksFitInTheLargestChange(t *testing.T) {
	const files = api.MaxOps
	name := func(i int) string { return fmt.Sprintf("f%04d.txt", i) }
	start := func(t *testing.T) (*apitest.Mem, api.Drive) {
		m := apitest.NewMem("test")
		d := m.Open(ada)
		ops := make([]api.Op, files)
		for i := range ops {
			ops[i] = putOp(name(i), readText)
		}
		commit(t, d, ops...)
		return m, d
	}
	edits := make([]in, files)
	for i := range edits {
		edits[i] = in{"action": "edit", "path": name(i), "old_text": "matte", "new_text": "foil"}
	}
	for _, tc := range []struct{ edits, at, commits int }{
		{files, files - 1, 2},
		{600, 0, 1}, // it still has room for its check, so the server merges it
		{600, 599, 2},
	} {
		changes := in{"changes": edits[:tc.edits]}
		t.Run(fmt.Sprintf("%d edits, other line in %d", tc.edits, tc.at), func(t *testing.T) {
			m, d := start(t)
			o := &others{Drive: m.Open(bot), times: 1, write: func(int) { put(t, d, name(tc.at), nextText) }}
			connect(t, o).ok("change", changes, fmt.Sprintf("Edited %d files", tc.edits))
			want(t, o.commits, tc.commits)
			want(t, content(t, d, name(tc.at)), bothText)
			want(t, content(t, d, name(tc.edits/2)), sentText)
		})
		t.Run(fmt.Sprintf("%d edits, deleted %d", tc.edits, tc.at), func(t *testing.T) {
			m, d := start(t)
			o := &others{Drive: m.Open(bot), times: 1, write: func(int) {
				put(t, d, name(tc.at), nextText)
				commit(t, d, api.Op{Kind: api.OpDelete, Path: name(tc.at)})
			}}
			connect(t, o).refused("change", changes, fmt.Sprintf("Change %d (", tc.at+1))
			want(t, content(t, d, name(tc.at)), "(not_found)")
			want(t, content(t, d, name(tc.edits/2)), readText)
		})
	}
	for _, older := range []int{files / 2, files/2 + 1} {
		t.Run(fmt.Sprintf("%d writes, all from an older rev", older), func(t *testing.T) {
			m, d := start(t)
			var ops []api.Op
			var writes []in
			for i := range older {
				e, err := d.Stat(t.Context(), name(i))
				if err != nil {
					t.Fatal(err)
				}
				op := putOp(name(i), nextText)
				op.Base = e.Rev
				ops = append(ops, op)
				writes = append(writes, in{"action": "write", "path": name(i), "content": sentText, "rev": e.Rev})
			}
			commit(t, d, ops...)
			a := connect(t, m.Open(bot))
			if older <= files/2 {
				a.ok("change", in{"changes": writes})
				want(t, content(t, d, name(0)), bothText)
			} else {
				a.refused("change", in{"changes": writes}, "Nothing was changed", "smaller groups")
				want(t, content(t, d, name(0)), nextText)
			}
		})
	}
}

// A short answer cannot be matched to the requested edits. The save may have
// landed, so point back to history and do not repeat it.
func TestGuardedChangeWithoutResults(t *testing.T) {
	d, w := twoWriters[0].open(t)
	put(t, d, "order.txt", readText)
	link := &lostCommitAnswer{Drive: w}
	a := connect(t, link)
	a.refused("edit", in{"path": "order.txt", "old_text": "matte", "new_text": "foil"}, "check history", `session "me"`)
	want(t, link.attempts, 1)
	want(t, content(t, d, "order.txt"), sentText)
}
