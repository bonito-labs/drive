package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func checkRecent(t *testing.T, d api.Drive, folder string, paths ...string) {
	t.Helper()
	files, err := d.(*Drive).RecentFiles(t.Context(), folder, "")
	must(t, err)
	var got []string
	for _, f := range files {
		got = append(got, f.Path)
		e, err := d.Stat(t.Context(), f.Path)
		must(t, err)
		if e.ID != f.ID || e.Actor != f.Actor || f.Time.IsZero() {
			t.Errorf("link and file disagree: %+v, %+v", f, e)
		}
	}
	if !slices.Equal(got, paths) {
		t.Fatalf("recent files in %q: got %q, want %q", folder, got, paths)
	}
}

func TestRecentLivePaths(t *testing.T) {
	t.Parallel()
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	first := save(t, d, "North/notes.md", 0, text("first"))
	save(t, d, "South/notes.md", 0, text("second"))
	save(t, d, first.Path, first.Rev, text("third"))
	move(t, d, "North", "North bank")
	save(t, d, "North/notes.md", 0, text("replacement"))
	checkRecent(t, d, "", "North/notes.md", "North bank/notes.md", "South/notes.md")
	checkRecent(t, d, "North bank", "North bank/notes.md")
	gone, err := d.Stat(bg, "North")
	must(t, err)
	_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: gone.ID, Base: gone.Rev}}})
	must(t, err)
	checkRecent(t, d, "", "North bank/notes.md", "South/notes.md")
	move(t, d, "South/notes.md", "North bank/other.md")
	checkRecent(t, d, "South")
	checkRecent(t, d, "North bank", "North bank/other.md", "North bank/notes.md")
	for _, folder := range []string{"North", "North bank/notes.md"} {
		if _, err := d.(*Drive).RecentFiles(bg, folder, ""); api.CodeOf(err) != api.CodeNotFound {
			t.Fatalf("folder %q: %v", folder, err)
		}
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := d.(*Drive).RecentFiles(ctx, "", ""); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestRecentRespectsFolderHistory(t *testing.T) {
	t.Parallel()
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, err := d.Info(bg)
	must(t, err)
	save(t, d, "hidden/sub/file", 0, text("hidden"))
	save(t, d, "team/red/x", 0, text("x"))
	save(t, d, "team/reddish/y", 0, text("y"))
	reader := narrowed(t, s, a, info.ID, "team/red", api.AgentToken)
	red, err := reader.Open(bg, info.ID)
	must(t, err)
	move(t, d, "hidden/sub", "team/red/incoming")
	checkRecent(t, red, "", "team/red/x")
	checkRecent(t, red, "team", "team/red/x")
	if _, err := red.(*Drive).RecentFiles(bg, "team/reddish", ""); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal(err)
	}
	visible, err := d.Stat(bg, "team/red")
	must(t, err)
	if rows, err := red.(*Drive).RecentFiles(bg, "team/red", visible.ID); err != nil || len(rows) != 1 || rows[0].Path != "team/red/x" {
		t.Fatalf("folder grant: %+v, %v", rows, err)
	}
	hidden, err := d.Stat(bg, "team/reddish")
	must(t, err)
	if rows, err := red.(*Drive).RecentFiles(bg, "team/reddish", hidden.ID); err != nil || len(rows) != 0 {
		t.Fatalf("outside the folder grant: %+v, %v", rows, err)
	}
	move(t, d, "team", "shared")
	checkRecent(t, red, "", "shared/red/x")
	move(t, d, "shared/red/x", "outside")
	checkRecent(t, red, "")
}

func TestRecentDraftAndLargeRemoval(t *testing.T) {
	t.Parallel()
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, err := d.Info(bg)
	must(t, err)
	save(t, d, "keep.md", 0, text("keep"))
	dr, err := a.CreateDraft(bg, info.ID, api.DraftRequest{Name: "test"})
	must(t, err)
	draft, err := a.Open(bg, dr.ID)
	must(t, err)
	save(t, draft, "try.md", 0, text("try"))
	var ops []api.Op
	for i := range 300 {
		ops = append(ops, put(fmt.Sprintf("tmp/%d", i), text("temp")))
	}
	_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
	must(t, err)
	folder, err := d.Stat(bg, "tmp")
	must(t, err)
	_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: folder.ID, Base: folder.Rev}}})
	must(t, err)
	checkRecent(t, draft, "", "try.md", "keep.md")
	checkRecent(t, d, "", "keep.md")
}

func TestRecentOrderSurvivesUnrelatedBulkChanges(t *testing.T) {
	t.Parallel()
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	batch := func(folder string, count int) {
		t.Helper()
		ops := make([]api.Op, count)
		for i := range ops {
			ops[i] = put(fmt.Sprintf("%s/%03d", folder, i), text("row"))
		}
		_, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
		must(t, err)
	}
	batch("keep", 20)
	before, err := d.(*Drive).RecentFiles(bg, "", "")
	must(t, err)
	if len(before) != 12 || before[0].Path != "keep/019" {
		t.Fatalf("wrong initial order: %v", before)
	}
	for _, folder := range []string{"first", "second"} {
		batch(folder, 300)
		e, err := d.Stat(bg, folder)
		must(t, err)
		_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: e.ID, Base: e.Rev}}})
		must(t, err)
		after, err := d.(*Drive).RecentFiles(bg, "", "")
		must(t, err)
		if !slices.Equal(before, after) {
			t.Fatalf("links changed after removing %s: %v", folder, after)
		}
	}
}
