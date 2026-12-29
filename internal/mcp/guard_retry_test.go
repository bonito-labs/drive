package mcp

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
)

func TestChangeRefreshesNumberedWritesAfterMoves(t *testing.T) {
	for _, backend := range twoWriters {
		t.Run(backend.name, func(t *testing.T) {
			d, w := backend.open(t)
			o := &others{Drive: w}
			a := connect(t, o)
			stale := func(from, to string) in {
				old := put(t, d, from, readText)
				put(t, d, from, nextText)
				return in{"action": "write", "path": to, "content": sentText, "rev": old.Rev}
			}
			put(t, d, "note", "a")
			changes := []in{
				stale("first", "first"),
				{"action": "edit", "path": "note", "old_text": "a", "new_text": "b"},
				{"action": "edit", "path": "note", "old_text": "b", "new_text": "c"}, // folded
				{"action": "move", "path": "note", "to": "note"},
				{"action": "move", "path": "in", "to": "stage"},
				{"action": "move", "path": "stage/b", "to": "final"},
				stale("in/b", "final"), stale("in/c", "stage/c"), stale("other.txt", "other.txt"),
			}
			for len(changes) < api.MaxOps-1 {
				changes = append(changes, in{"action": "write", "path": "marker", "content": "x"})
			}
			changes = append(changes, stale("last", "last"))
			args := in{"changes": changes}
			reply, ok := a.call("change", args)
			want(t, ok, false)
			want(t, o.commits, 0)
			want(t, content(t, d, "marker"), "(not_found)")
			want(t, content(t, d, "note"), "a")
			want(t, content(t, d, "final"), "(not_found)")
			want(t, content(t, d, "stage/c"), "(not_found)")
			for _, part := range []string{"1,7-9,1000", "at least 4 of the 5", "in/b", "in/c"} {
				if !strings.Contains(reply, part) {
					t.Fatalf("missing %q in %s", part, reply)
				}
			}

			// The two moves did not run. Read at the old names and leave one write
			// to the usual merge. One check still fits because two edits folded.
			for n, p := range map[int]string{1: "first", 7: "in/b", 8: "in/c", 1000: "last"} {
				a.ok("read", in{"path": p}, "quantity: 900")
				changes[n-1]["content"] = bothText
				delete(changes[n-1], "rev")
			}
			if reply, ok := a.call("change", args); !ok {
				t.Fatal(reply)
			}
			want(t, o.commits, 1)
			want(t, content(t, d, "marker"), "x")
			want(t, content(t, d, "note"), "c")
			for _, p := range []string{"first", "final", "stage/c", "other.txt", "last"} {
				want(t, content(t, d, p), bothText)
			}
		})
	}
}

func TestLargeChangeListsEveryStaleWrite(t *testing.T) {
	// All writes, alternating writes, then pairs with one gap.
	for _, step := range []int{1, 2, 3} {
		b := &batch{}
		var groups []string
		for i := range api.MaxOps {
			path := fmt.Sprintf("f%d", i+1)
			if i == 0 {
				path = strings.Repeat("長", 80) + "/"
				path = strings.Repeat(path, 16) + "end"
			}
			op := api.Op{Kind: api.OpPut, Path: path, Base: 1}
			if step == 1 || (i+1)%step != 0 {
				op.OnConflict = api.Merge
				if step == 2 {
					groups = append(groups, fmt.Sprint(i+1))
				}
				if step == 3 && i%step == 0 {
					s := fmt.Sprint(i + 1)
					if i+1 < api.MaxOps {
						s += fmt.Sprintf("-%d", i+2)
					}
					groups = append(groups, s)
				}
			}
			if i == api.MaxOps-1 && op.OnConflict == api.Merge {
				path = "before-move"
			}
			b.ops = append(b.ops, op)
			b.from = append(b.from, api.Entry{Path: path, Rev: 2})
			b.item = append(b.item, i)
		}
		if step == 1 {
			groups = []string{"1-1000"}
		}
		_, _, err := b.guarded()
		if err == nil {
			t.Fatal("expected refusal")
		}
		got := err.Error()
		if step != 2 && !strings.Contains(got, "before-move") {
			t.Fatal("omitted the path of the moved file")
		}
		if len(got) > maxNote || !utf8.ValidString(got) || strings.Contains(got, "長") ||
			!strings.Contains(got, strings.Join(groups, ",")) || !strings.Contains(got, "omitted") {
			t.Fatalf("step %d, %d bytes: %s", step, len(got), got)
		}
	}
}
