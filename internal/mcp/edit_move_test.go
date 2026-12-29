package mcp

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestChangeRefusesAMovedFile(t *testing.T) {
	const old, moved = "src/options.go", "lib/options.go"
	const initial, edited = "const color = blue\n", "const color = green\n"
	const other = "const color = blue\n// different file\n"
	for _, tc := range []struct {
		name, from, to      string
		reuse, write, retry bool
	}{
		{name: "file", from: old, to: moved},
		{name: "folder", from: "src", to: "lib"},
		{name: "replacement", from: old, to: moved, reuse: true},
		{name: "write", from: old, to: moved, write: true},
		{name: "retry after another edit", from: old, to: moved, reuse: true, retry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := apitest.NewMem("test")
			d := m.Open(ada)
			const main = "const build = 1\n"
			mainNow := main
			if tc.retry {
				mainNow += "// by Ada\n"
			}
			put(t, d, "main.go", main)
			start := put(t, d, old, initial)
			o := &others{Drive: m.Open(bot), times: 1, write: func(int) {
				_, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
					{Kind: api.OpMove, Path: tc.from, To: tc.to, Base: start.Rev},
				}})
				if err != nil {
					t.Error(err)
				}
				if tc.reuse {
					put(t, d, old, other)
				}
				if tc.retry {
					// The first edit will need a retry before the drive sees the second.
					put(t, d, "main.go", mainNow)
				}
			}}
			a := connect(t, o)
			a.ok("grep", in{"pattern": "color = blue"}, old)
			a.ok("read", in{"path": old}, "rev 2")
			target := in{"action": "edit", "path": old, "old_text": "blue", "new_text": "green"}
			if tc.write {
				target = in{"action": "write", "path": old, "content": edited, "rev": start.Rev}
			}
			args := in{"changes": []in{
				{"action": "edit", "path": "main.go", "old_text": "build = 1", "new_text": "build = 2", "replace_all": true},
				target,
			}}
			rev := 3
			if tc.from == "src" {
				rev = 2 // moving a folder leaves its children's revs alone
			}
			a.refused("change", args, "Nothing was changed. Change 2", fmt.Sprintf("%s, rev %d", moved, rev), "Read")
			want(t, o.commits, 1)
			want(t, content(t, d, "main.go"), mainNow)
			if tc.reuse {
				want(t, content(t, d, old), other)
			} else {
				want(t, content(t, d, old), "(not_found)")
			}
			want(t, content(t, d, moved), initial)

			a.ok("read", in{"path": moved}, "color = blue")
			target["path"] = moved
			if tc.write {
				target["rev"] = rev
			}
			a.ok("change", args)
			want(t, o.commits, 2)
			want(t, content(t, d, moved), edited)
			end, err := d.Stat(t.Context(), moved)
			if err != nil {
				t.Fatal(err)
			}
			want(t, end.ID, start.ID)
			companion, err := d.Stat(t.Context(), "main.go")
			if err != nil {
				t.Fatal(err)
			}
			want(t, end.Rev, companion.Rev)
		})
	}
}

func TestChangeCreatesAFileAfterMovingTheOriginal(t *testing.T) {
	d, a := pair(t)
	put(t, d, "plan.md", "draft")
	a.ok("change", in{"changes": []in{
		{"action": "move", "path": "plan.md", "to": "archive.md"},
		{"action": "write", "path": "plan.md", "content": "new"},
		{"action": "edit", "path": "archive.md", "old_text": "draft", "new_text": "old"},
	}})
	want(t, content(t, d, "plan.md"), "new")
	want(t, content(t, d, "archive.md"), "old")
}

func TestLaterEditsStayWithTheirFileAcrossMoves(t *testing.T) {
	for _, tc := range []struct{ name, path, moved string }{
		{"files", "live", "old"},
		{"folder", "live/x", "old/x"},
		{"folders above", "live/sub/x", "old/sub/x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, a := pair(t)
			put(t, d, tc.path, "alpha one\n")
			put(t, d, "next"+strings.TrimPrefix(tc.path, "live"), "beta one\n")
			a.ok("change", in{"changes": []in{
				{"action": "edit", "path": tc.path, "old_text": "one", "new_text": "two"},
				{"action": "move", "path": "live", "to": "old"},
				{"action": "move", "path": "next", "to": "live"},
				{"action": "edit", "path": tc.path, "old_text": "one", "new_text": "three"},
			}})
			want(t, content(t, d, tc.moved), "alpha two\n")
			want(t, content(t, d, tc.path), "beta three\n")
		})
	}
}
