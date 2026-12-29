package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// Compare the picker with the ordinary listing, including its grant and draft views.
func checkFolderChoices(t *testing.T, d api.Drive, path string) FolderPage {
	t.Helper()
	view, err := d.List(bg, api.ListOptions{Folder: path})
	must(t, err)
	var want []FolderChoice
	for _, e := range view.Entries {
		if e.Kind == api.Folder {
			want = append(want, FolderChoice{ID: e.ID, Name: e.Name, Path: e.Path})
		}
	}
	got, err := d.(*Drive).Folders(bg, path, "", "", 0)
	must(t, err)
	if got.Entries == nil || got.Cursor != "" || !slices.Equal(got.Entries, want) {
		t.Fatalf("%q: got %+v, want %+v", path, got, want)
	}
	return got
}

func TestFolderPickerScope(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, err := d.Info(bg)
	must(t, err)
	for _, p := range []string{"team/red/A/x", "team/red/B/x", "team/red/note", "team/reddish/outside/x", "hidden/other/x"} {
		save(t, d, p, 0, text("x"))
	}
	reader := narrowed(t, s, a, info.ID, "team/red", api.AgentToken)
	red, err := reader.Open(bg, info.ID)
	must(t, err)
	checkFolderChoices(t, red, "")
	if p := checkFolderChoices(t, red, "team"); p.ID != "" {
		t.Fatal("disclosed an ancestor outside the grant")
	}
	inside := checkFolderChoices(t, red, "team/red")
	for _, p := range []string{"team/reddish", "hidden"} {
		if _, err := red.(*Drive).Folders(bg, p, inside.ID, "", 0); api.CodeOf(err) != api.CodeNotFound {
			t.Fatalf("%q outside grant: %v", p, err)
		}
	}
	move(t, d, "team", "renamed")
	if got := checkFolderChoices(t, red, "renamed/red"); got.ID != inside.ID || got.Seq <= inside.Seq {
		t.Fatal("lost folder identity after an ancestor moved")
	}
}

func TestFolderPickerDraft(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, err := d.Info(bg)
	must(t, err)
	save(t, d, "own/same/x", 0, text("x"))
	save(t, d, "own/before/x", 0, text("x"))
	draft, err := a.CreateDraft(bg, info.ID, api.DraftRequest{Name: "Draft"})
	must(t, err)
	view, err := a.Open(bg, draft.ID)
	must(t, err)
	move(t, view, "own/before", "own/after")
	save(t, d, "own/new/x", 0, text("x"))
	save(t, view, "own/drafted/x", 0, text("x"))
	checkFolderChoices(t, d, "own")
	checkFolderChoices(t, view, "own")
}

func TestFolderPickerPageLimit(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	for i := 0; i <= api.MaxPage; i += api.MaxOps {
		var ops []api.Op
		for j := i; j < min(i+api.MaxOps, api.MaxPage+1); j++ {
			ops = append(ops, api.Op{Kind: api.OpMkdir, Path: fmt.Sprintf("%04d", j)})
		}
		_, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
		must(t, err)
	}
	picker := d.(*Drive)
	page, err := picker.Folders(bg, "", api.RootID, "", api.MaxPage+1)
	must(t, err)
	if len(page.Entries) != api.MaxPage || page.Cursor == "" {
		t.Fatalf("first page: %d entries, cursor %q", len(page.Entries), page.Cursor)
	}
	last, err := picker.Folders(bg, "", page.ID, page.Cursor, 0)
	must(t, err)
	if last.Seq != page.Seq || last.Cursor != "" || len(last.Entries) != 1 || last.Entries[0].Path != fmt.Sprintf("%04d", api.MaxPage) {
		t.Fatalf("last page: %+v", last)
	}
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := picker.Folders(ctx, "", "", "", 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
