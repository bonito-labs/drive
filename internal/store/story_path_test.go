package store

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestStoryPathOrdinaryMoves(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	after := commitPaths(t, all, api.Op{Kind: api.OpMkdir, Path: "p/g/docs/草稿"})
	commitPaths(t, all,
		fzPut("p/g/docs/草稿/Cafe\u0301.txt", "x", 0),
		api.Op{Kind: api.OpMove, Path: "p/g/docs/草稿", To: "p/g/docs/完成"},
		api.Op{Kind: api.OpMove, Path: "p/g/docs/完成/Café.txt", To: "p/g/tmp"},
		api.Op{Kind: api.OpMove, Path: "p/g/tmp", To: "p/g/docs/完成/原稿.txt"},
		api.Op{Kind: api.OpDelete, Path: "p/g/docs/完成/原稿.txt"},
	)
	want := []string{
		"put p/g/docs/草稿/Café.txt (1)",
		"move p/g/docs/完成 from p/g/docs/草稿",
		"move p/g/tmp from p/g/docs/完成/Café.txt (1)",
		"move p/g/docs/完成/原稿.txt from p/g/tmp (1)",
		"delete p/g/docs/完成/原稿.txt (1)",
	}
	if got := brief(feedAfter(t, in, after)); !slices.Equal(got, want) {
		t.Errorf("told %q, want %q", got, want)
	}
}

func TestStoryPathOrdinaryRestore(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	after := commitPaths(t, all, fzPut("p/g/team/archive/old", "x", 0))
	folder, err := all.Stat(bg, "p/g/team/archive")
	must(t, err)
	deleted := commitPaths(t, all, api.Op{Kind: api.OpDelete, Path: folder.Path})
	commitPaths(t, all,
		api.Op{Kind: api.OpRestore, ID: folder.ID, Base: deleted, To: "p/g/recovered"},
		fzPut("p/g/recovered/new", "yy", 0),
	)
	want := []string{
		"delete p/g/team/archive",
		"restore p/g/recovered",
		"put p/g/recovered/new (2)",
	}
	if got := brief(feedAfter(t, in, after)); !slices.Equal(got, want) {
		t.Errorf("told %q, want %q", got, want)
	}
}

// A file edited just before its grandparent is deleted still belongs in
// the trash. The last walk has to notice the deletion above the file.
func TestStoryPathFinalDeletedAncestor(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	const path = "p/g/group/drafts/one"
	commitPaths(t, all, fzPut(path, "x", 0))
	seq := commitPaths(t, all,
		fzPut(path, "xy", 0),
		api.Op{Kind: api.OpDelete, Path: "p/g/group"},
	)
	page, err := in.List(bg, api.ListOptions{Deleted: true, Gone: path})
	must(t, err)
	if len(page.Gone) != 1 {
		t.Fatalf("got %d deletions for %q, want one", len(page.Gone), path)
	}
	g := page.Gone[0]
	if g.With != "p/g/group" || g.Seq != seq || g.Entry.Path != path || !g.Entry.Deleted || g.Entry.Rev != seq {
		t.Errorf("got %+v, want %q deleted with p/g/group at %d", g, path, seq)
	}
}

func TestStoryPathLimitsFinalWalk(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	after := commitPaths(t, all, api.Op{Kind: api.OpMkdir, Path: "p/g/sub"})
	seq := commitPaths(t, all,
		fzPut("p/g/sub/a", "x", 0),
		api.Op{Kind: api.OpMove, Path: "p/g/sub/a", To: "p/g/sub/b"},
		api.Op{Kind: api.OpDelete, Path: "p/g/sub/b"},
	)
	changes := feedAfter(t, all, after)
	if len(changes) != 3 {
		t.Fatalf("owner saw %q", brief(changes))
	}
	id := changes[0].Entry.ID

	// The put, both sides of the move, the delete and the final walk each
	// visit the file and sub. Only the first visit to sub reads it.
	const work = 5*2 + readSteps
	for _, c := range []struct {
		budget int
		want   story
	}{
		{work, story{
			tells: map[int64]telling{
				0: {kind: api.OpPut, path: "p/g/sub/a"},
				1: {kind: api.OpMove, path: "p/g/sub/b", from: "p/g/sub/a"},
				2: {kind: api.OpDelete, path: "p/g/sub/b"},
			},
			gone: map[string]string{id: "p/g/sub/b"},
		}},
		{work - 1, story{
			tells: map[int64]telling{0: {kind: api.OpRestore, path: "p/g", folder: true}},
			lost:  true,
		}},
	} {
		var got *story
		must(t, in.view(bg, func(a access) error {
			a.budget = c.budget
			var err error
			got, err = a.story(seq)
			return err
		}))
		if got == nil || got.lost != c.want.lost || !maps.Equal(got.tells, c.want.tells) || !maps.Equal(got.gone, c.want.gone) {
			t.Errorf("with %d steps got %+v, want %+v", c.budget, got, c.want)
		}
	}
}

func TestStoryPassReusesStoredNodesOnly(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	before := commitPaths(t, all, fzPut("p/g/a", "x", 0))
	commitPaths(t, all, api.Op{Kind: api.OpMove, Path: "p/g/a", To: "p/g/b"})
	file, err := all.Stat(bg, "p/g/b")
	must(t, err)

	must(t, in.view(bg, func(a access) error {
		a.meter = &meter{ctx: bg, left: maxSteps}
		old := a.t.q.tree(a.t.drive, before).metered(a.meter)
		steps := []step{{op: api.OpMove, node: node{Entry: file}}}
		var ends map[string]*part
		for pass := range 2 {
			next, _, _, err := a.follow(steps, old, true, true, ends)
			if err != nil {
				return err
			}
			if s := steps[0]; s.from != "a" || s.to != "b" {
				t.Errorf("pass %d moved %q to %q", pass, s.from, s.to)
			}
			ends = next
			// The second pass can walk the path but cannot afford another read.
			a.meter.left = readSteps - 1
		}
		return nil
	}))
}

func TestStoryPathLimitsCancellation(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	commitPaths(t, all, api.Op{Kind: api.OpMkdir, Path: "p/g/sub"})
	seq := commitPaths(t, all, fzPut("p/g/sub/a", "x", 0))
	file, err := all.Stat(bg, "p/g/sub/a")
	must(t, err)

	// Arrange the next context check at the parent, first while building
	// the path and then on the final walk that discards it.
	for _, at := range []int{readSteps + 2, readSteps + 4} {
		ctx := &ending{Context: bg}
		m := &meter{ctx: ctx, left: at, seen: 1000 - at}
		steps := []step{{op: api.OpPut, fresh: true, node: node{Entry: file}}}
		var parts map[string]*part
		err := in.view(bg, func(a access) error {
			a.meter = m
			var err error
			old := a.t.q.tree(a.t.drive, seq-1).metered(m)
			parts, _, _, err = a.follow(steps, old, true, true, nil)
			return err
		})
		if !errors.Is(err, context.Canceled) || parts != nil || m.left != 0 || ctx.asked != 1 {
			t.Errorf("cancel at %d: got %v, parts %v, %d steps left, %d checks", at, err, parts, m.left, ctx.asked)
		}
	}
}

// Only the last file stays under p/g. Discard its old path outside
// the folder before building the path for the restore.
func TestStoryPathLimitsSkippedChanges(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	after := commitPaths(t, all,
		api.Op{Kind: api.OpMkdir, Path: "q/box"},
		fzPut("q/note", "y", 0),
	)
	commitPaths(t, all,
		api.Op{Kind: api.OpMove, Path: "q/box", To: "p/g/box"},
		fzPut("p/g/box/inside", "x", 0),
		api.Op{Kind: api.OpMove, Path: "p/g/box", To: "q/box"},
		api.Op{Kind: api.OpMove, Path: "q/note", To: "p/g/visible"},
	)
	want := []string{"restore p/g/visible (1)"}
	if got := brief(feedAfter(t, in, after)); !slices.Equal(got, want) {
		t.Errorf("told %q, want %q", got, want)
	}
}
