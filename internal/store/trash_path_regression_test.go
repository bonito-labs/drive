package store

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestTrashPathDuringAncestorMoves(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	const folder = "p/g/docs"
	const child = folder + "/file"
	commitPaths(t, all, fzPut(child, "x", 0))
	dir, err := all.Stat(bg, folder)
	must(t, err)
	file, err := all.Stat(bg, child)
	must(t, err)
	seq := commitPaths(t, all,
		api.Op{Kind: api.OpMove, Path: "p", To: "hidden"},
		api.Op{Kind: api.OpDelete, Path: "hidden/g/docs"},
		api.Op{Kind: api.OpMove, Path: "hidden", To: "p"},
	)

	for _, tc := range []struct{ path, id, with string }{
		{folder, dir.ID, ""},
		{child, file.ID, folder},
	} {
		page, err := in.List(bg, api.ListOptions{Deleted: true, Gone: tc.path})
		must(t, err)
		if len(page.Gone) != 1 || page.Gone[0].Entry.ID != tc.id || page.Gone[0].Entry.Path != tc.path || page.Gone[0].With != tc.with || page.Gone[0].Seq != seq {
			t.Errorf("gone at %q = %+v", tc.path, page.Gone)
		}
	}
	const stored = "hidden/g/docs"
	hidden, err := in.List(bg, api.ListOptions{Deleted: true, Gone: stored})
	must(t, err)
	if len(hidden.Gone) != 0 {
		t.Errorf("folder reader found the temporary path: %+v", hidden.Gone)
	}
	owner, err := all.List(bg, api.ListOptions{Deleted: true, Gone: stored})
	must(t, err)
	if len(owner.Gone) != 1 || owner.Gone[0].Entry.ID != dir.ID {
		t.Errorf("owner lookup at %q = %+v", stored, owner.Gone)
	}

	commitPaths(t, all, api.Op{Kind: api.OpRestore, ID: dir.ID, Base: seq, To: folder})
	page, err := in.List(bg, api.ListOptions{Deleted: true, AsOf: seq})
	must(t, err)
	if len(page.Entries) != 1 || page.Entries[0].Path != folder {
		t.Errorf("trash before restore = %+v", page.Entries)
	}
}
