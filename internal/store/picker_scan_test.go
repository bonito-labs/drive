package store

import (
	"fmt"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestFolderPickerResumeAfterFile(t *testing.T) {
	t.Parallel()
	_, d := person(t, fresh(t))
	must(t, commitOps(d,
		api.Op{Kind: api.OpMkdir, Path: "Docs/A"},
		put("Docs/B.txt", text("skip")),
		api.Op{Kind: api.OpMkdir, Path: "Docs/C"},
		put("Docs/D.txt", text("end")),
	))
	picker := d.(*Drive)
	first, err := picker.Folders(bg, "Docs", "", "", 1)
	must(t, err)
	if first.ID == "" || len(first.Entries) != 1 || first.Entries[0].Path != "Docs/A" || first.Cursor != "Docs/B.txt" {
		t.Fatalf("first page: %+v", first)
	}
	move(t, d, first.Cursor, "Docs/0.txt")
	last, err := picker.Folders(bg, "Docs", first.ID, first.Cursor, 1)
	must(t, err)
	if last.ID != first.ID || last.Seq <= first.Seq || len(last.Entries) != 1 || last.Entries[0].Path != "Docs/C" || last.Cursor != "" {
		t.Fatalf("resuming after a moved file: %+v", last)
	}
	move(t, d, "Docs", "Archive")
	apply(t, d, api.Op{Kind: api.OpMkdir, Path: "Docs/New"})
	if _, err := picker.Folders(bg, "Docs", first.ID, first.Cursor, 1); api.CodeOf(err) != api.CodeStale {
		t.Fatalf("resuming in a replacement folder: %v", err)
	}
}

func TestFolderPickerScanBound(t *testing.T) {
	if testing.Short() {
		t.Skip("creates a full scan of files")
	}
	_, d := person(t, fresh(t))
	picker := d.(*Drive)
	for start := 0; start < maxScan; start += api.MaxOps {
		var ops []api.Op
		for i := start; i < min(start+api.MaxOps, maxScan); i++ {
			ops = append(ops, put(fmt.Sprintf("%05d", i), &api.Content{}))
		}
		must(t, commitOps(d, ops...))
	}
	empty := func(cursor string) {
		t.Helper()
		page, err := picker.Folders(bg, "", api.RootID, "", 1)
		must(t, err)
		if page.Entries == nil || len(page.Entries) != 0 || page.Cursor != cursor {
			t.Fatalf("got %+v, want empty page with cursor %q", page, cursor)
		}
	}
	empty("")
	cursor := fmt.Sprintf("%05d", maxScan-1)
	putFile(t, d, "extra", "", 0)
	empty(cursor)
	folder := apply(t, d, api.Op{Kind: api.OpMkdir, Path: "destination"})
	empty(cursor)
	last, err := picker.Folders(bg, "", api.RootID, cursor, 1)
	must(t, err)
	if last.Cursor != "" || len(last.Entries) != 1 || last.Entries[0].ID != folder.ID {
		t.Fatalf("resuming at scan bound: %+v", last)
	}
}
