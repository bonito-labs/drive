package cli

import (
	"context"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func offlineServerBaseline(t *testing.T, d api.Drive, part string) (offlineReceipt, []offlineRow) {
	t.Helper()
	info, err := d.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := offlinePlan(t.Context(), d, info, part)
	if err != nil {
		t.Fatal(err)
	}
	var rows []offlineRow
	for _, item := range r.Entries {
		rows = append(rows, offlineRow{offlineEntry: item, LocalStatus: "matched", LocalCID: item.CID})
	}
	return r, rows
}

func TestOfflineServerIdentity(t *testing.T) {
	r := newRig(t)
	a := r.write("Trip/a", "base")
	b := r.write("Trip/b", "same")
	c := r.write("Trip/c", "old")
	gone := r.write("Trip/gone", "old")
	x := r.write("Trip/x", "same")
	plain := r.write("Trip/plain", "same")
	exec := r.write("Trip/script", "abc")
	baseline, rows := offlineServerBaseline(t, r.drive, "Trip")
	for i := range rows {
		if rows[i].ID == a.ID {
			rows[i].LocalStatus, rows[i].LocalCID = "changed", "offline edit"
		}
	}
	rows = append(rows, offlineRow{offlineEntry: offlineEntry{Local: "new", Kind: api.File}, LocalStatus: "extra"})
	before := slices.Clone(rows)

	// A second writer moves two files, deletes two others and changes a
	// revision without changing its content. The first writer then edits
	// one moved file, reuses old paths and creates a new file.
	_, err := r.drive.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpMove, ID: a.ID, Base: a.Rev, To: "Other/z"},
		{Kind: api.OpMove, ID: b.ID, Base: b.Rev, To: "Trip/B2"},
		{Kind: api.OpDelete, ID: gone.ID, Base: gone.Rev},
		{Kind: api.OpDelete, ID: x.ID, Base: x.Rev},
		{Kind: api.OpPut, ID: exec.ID, Base: exec.Rev, Content: &api.Content{Inline: []byte("abc"), Size: 3}, Exec: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	moved := r.write("Other/z", "head")
	occupant := r.write("Trip/b", "same")
	replacement := r.write("Trip/x", "same")
	r.write("Trip/c", "new")
	r.write("Trip/new", "server only")
	r.write("Trip2/unrelated", "skip")
	head := r.seq()
	got, seq, err := compareOfflineServer(t.Context(), pages{r.drive}, baseline, rows)
	if err != nil || seq != head || r.seq() != head || !slices.Equal(before, rows) {
		t.Fatalf("comparison seq %d, want %d, changed input %v, error %v", seq, head, !slices.Equal(before, rows), err)
	}
	original := map[string]offlineRow{}
	var extras []string
	for _, row := range got {
		switch {
		case row.ID != "":
			original[row.ID] = row
		case row.ServerStatus == "extra":
			extras = append(extras, row.CurrentPath)
		case row != rows[len(rows)-1]:
			t.Errorf("local extra changed: %+v", row)
		}
	}
	if len(got) != len(rows)+2 || !slices.Equal(extras, []string{"Trip/b", "Trip/new"}) {
		t.Errorf("unexpected extras %q in %d rows", extras, len(got))
	}
	for _, want := range []struct {
		base                     api.Entry
		state, path, replacement string
	}{
		{a, "moved_changed", "Other/z", ""},
		{b, "moved", "Trip/B2", occupant.ID},
		{c, "changed", c.Path, ""},
		{gone, "missing", "", ""},
		{x, "replaced", "", replacement.ID},
		{plain, "matched", plain.Path, ""},
		{exec, "changed", exec.Path, ""},
	} {
		row := original[want.base.ID]
		if row.Rev != want.base.Rev || row.Path != want.base.Path || row.CID != want.base.CID ||
			row.ServerStatus != want.state || row.CurrentPath != want.path || row.ReplacementID != want.replacement ||
			want.path != "" && row.CurrentID != want.base.ID || want.path == "" && row.CurrentID != "" {
			t.Errorf("want %+v, got %+v", want, row)
		}
	}
	if row := original[a.ID]; row.LocalStatus != "changed" || row.LocalCID != "offline edit" || row.CurrentRev != moved.Rev || row.CurrentCID != moved.CID {
		t.Errorf("lost one writer's edit: %+v", row)
	}
}

func TestOfflineServerMovedSelection(t *testing.T) {
	r := newRig(t)
	e := r.write("Trip/doc", "unchanged")
	baseline, rows := offlineServerBaseline(t, r.drive, "Trip")
	top := baseline.Entries[0]
	_, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpMove, ID: top.ID, Base: top.Rev, To: "Archive/Trip"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	r.write("Archive/Trip/added", "new")
	got, _, err := compareOfflineServer(t.Context(), pages{r.drive}, baseline, rows)
	if err != nil || len(got) != 3 || got[0].ServerStatus != "moved" || got[0].CurrentPath != "Archive/Trip" ||
		got[1].ServerStatus != "moved" || got[1].CurrentRev != e.Rev || got[1].CurrentPath != "Archive/Trip/doc" ||
		got[2].ServerStatus != "extra" || got[2].CurrentPath != "Archive/Trip/added" {
		t.Fatalf("moved selection: %+v, %v", got, err)
	}
}

func TestOfflineServerScope(t *testing.T) {
	r := newRig(t)
	e := r.write("Trip/doc", "unchanged")
	view := r.mem.Open(apitest.Grant{Prefix: "Trip", ReadOnly: true})
	baseline, rows := offlineServerBaseline(t, view, "Trip")
	_, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "Other/private"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := compareOfflineServer(t.Context(), view, baseline, rows)
	if err != nil || len(got) != 2 || got[1].ServerStatus != "missing" || got[1].CurrentPath != "" {
		t.Fatalf("moved out of view: %+v, %v", got, err)
	}
}

func TestOfflineServerEmptyFolder(t *testing.T) {
	r := newRig(t)
	baseline, rows := offlineServerBaseline(t, r.drive, "")
	if got, seq, err := compareOfflineServer(t.Context(), r.drive, baseline, rows); err != nil || seq != 0 || len(got) != 0 {
		t.Fatalf("empty drive: %+v, seq %d, %v", got, seq, err)
	}
	mkdir := api.Op{Kind: api.OpMkdir, Path: "empty"}
	created, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{mkdir}})
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := compareOfflineServer(t.Context(), r.drive, baseline, rows)
	if err != nil || len(got) != 1 || got[0].ServerStatus != "extra" || got[0].Kind != api.Folder || got[0].CurrentPath != "empty" {
		t.Fatalf("new empty folder: %+v, %v", got, err)
	}
	baseline, rows = offlineServerBaseline(t, r.drive, "empty")
	top := created.Results[0].Entry
	_, err = r.seed.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpDelete, ID: top.ID, Base: created.Seq},
	}})
	if err != nil {
		t.Fatal(err)
	}
	recreated, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{mkdir}})
	if err != nil {
		t.Fatal(err)
	}
	got, _, err = compareOfflineServer(t.Context(), r.drive, baseline, rows)
	if err != nil || len(got) != 1 || got[0].ServerStatus != "replaced" || got[0].ID != top.ID || got[0].ReplacementID != recreated.Results[0].Entry.ID {
		t.Fatalf("recreated empty folder: %+v, %v", got, err)
	}
}

func TestOfflineServerSnapshot(t *testing.T) {
	r := newRig(t)
	r.write("a", "first")
	r.write("b", "second")
	c := r.write("c", "last")
	baseline, rows := offlineServerBaseline(t, r.drive, "")
	requests := 0
	busy := exportListing{Drive: pages{r.drive}, list: func(opt api.ListOptions, p *api.EntryPage) error {
		requests++
		if opt.AsOf != baseline.Seq {
			t.Fatalf("unpinning page %d: %+v", requests, opt)
		}
		if requests == 1 {
			r.write("c", "later")
			r.write("d", "added")
		}
		return nil
	}}
	got, seq, err := compareOfflineServer(t.Context(), busy, baseline, rows)
	if err != nil || requests != 2 || seq != baseline.Seq || len(got) != 3 || got[2].CurrentRev != c.Rev || got[2].ServerStatus != "matched" {
		t.Fatalf("mixed snapshots after %d pages: %+v, seq %d, %v", requests, got, seq, err)
	}

	for _, mode := range []string{"drive", "epoch", "rollback", "prefix", "no snapshot", "new epoch", "rewind", "lost page", "cursor loop", "duplicate ID", "out of order"} {
		t.Run(mode, func(t *testing.T) {
			src := baseline
			switch mode {
			case "drive":
				src.Drive = "another-drive"
			case "epoch":
				src.Epoch = "before-restore"
			case "rollback":
				src.Seq = r.seq() + 1
			case "prefix":
				src.Prefix = "other"
			}
			server := exportListing{Drive: pages{r.drive}, list: func(opt api.ListOptions, p *api.EntryPage) error {
				if mode == "no snapshot" {
					p.Snapshot = nil
				} else if opt.Cursor != "" {
					switch mode {
					case "new epoch":
						p.Snapshot.Epoch = "after-restore"
					case "rewind":
						p.Snapshot.Seq--
					case "lost page":
						return context.Canceled
					case "cursor loop":
						p.Cursor = opt.Cursor
					case "duplicate ID":
						p.Entries[0].ID = c.ID
						p.Entries[1].ID = c.ID
					case "out of order":
						slices.Reverse(p.Entries)
					}
				}
				return nil
			}}
			if got, seq, err := compareOfflineServer(t.Context(), server, src, rows); err == nil || got != nil || seq != 0 {
				t.Fatalf("accepted %s: %+v, seq %d, %v", mode, got, seq, err)
			}
		})
	}
}
