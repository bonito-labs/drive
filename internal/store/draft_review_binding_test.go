package store

import (
	"path"
	"reflect"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestDraftReviewBinding(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, file, next, remove string
		replaceFolder, pickOther bool
	}{
		{name: "file case", file: "a.txt", next: "A.txt", remove: "A.txt"},
		{name: "folder case", file: "docs/a.txt", next: "Docs/a.txt", remove: "Docs", replaceFolder: true},
		{name: "parent case", file: "team/docs/a.txt", next: "team/Docs/a.txt", remove: "team/Docs/a.txt"},
		{name: "renamed parent", file: "docs/a.txt", next: "archive/a.txt", remove: "archive/a.txt"},
		{name: "new folder loses child", file: "docs/a.txt", next: "docs/a.txt", remove: "docs/a.txt", replaceFolder: true},
		{name: "only an independent change", file: "docs/a.txt", next: "docs/a.txt", remove: "docs/a.txt", replaceFolder: true, pickOther: true},
		{name: "unrelated drive update", file: "a.txt", next: "A.txt"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := open(t, t.TempDir())
			t.Cleanup(func() { must(t, s.Close()) })
			a, drive := person(t, s)
			stat := func(d api.Drive, p string) api.Entry {
				t.Helper()
				e, err := d.Stat(bg, p)
				must(t, err)
				return e
			}
			seq := func(d api.Drive) int64 {
				t.Helper()
				info, err := d.Info(bg)
				must(t, err)
				return info.Seq
			}
			check := func(d api.Drive, e api.Entry, text string) {
				t.Helper()
				got := stat(d, e.Path)
				if got.ID != e.ID || got.Path != e.Path || got.Parent != e.Parent || got.Kind != e.Kind {
					t.Fatalf("got %+v, want %+v", got, e)
				}
				if e.Kind == api.File {
					reads(t, d, e.ID, 0, []byte(text))
				}
			}
			listed := func(r api.DraftReview, kind api.OpKind, e api.Entry) {
				t.Helper()
				for _, change := range r.Changed {
					if change.Kind == kind && change.Entry.ID == e.ID && change.Entry.Path == e.Path {
						return
					}
				}
				t.Fatalf("review missing %s of %s at %s", kind, e.ID, e.Path)
			}

			const text = "same bytes\n"
			file := putFile(t, drive, c.file, text, 0)
			var other api.Entry
			if c.remove == "" {
				other = putFile(t, drive, "other.txt", "before\n", 0)
			}
			draft, on := drafted(t, a, drive, "replace")
			remove := func(e api.Entry) {
				t.Helper()
				if e.Kind == api.Folder {
					e.Rev = seq(on)
				}
				apply(t, on, api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
			}
			old, from, to := file, path.Dir(c.file), path.Dir(c.next)
			var parent, folder api.Entry
			if from != "." {
				parent = stat(drive, from)
				if c.replaceFolder {
					old = parent
				} else {
					move(t, on, from, to)
				}
			}
			remove(old)
			next := putFile(t, on, c.next, text, 0)
			if next.ID == file.ID {
				t.Fatal("the file was not replaced")
			}
			check(on, next, text)
			var picked api.Entry
			if c.pickOther {
				picked = putFile(t, on, "picked.txt", "chosen\n", 0)
			}
			seen, err := a.UpdateDraft(bg, draft.ID)
			must(t, err)
			listed(seen, api.OpDelete, old)
			listed(seen, api.OpPut, next)
			if from != "." {
				folder = stat(on, to)
				if c.replaceFolder {
					if folder.ID == parent.ID {
						t.Fatal("the folder was not replaced")
					}
					listed(seen, api.OpMkdir, folder)
				} else {
					if folder.ID != parent.ID {
						t.Fatal("the folder changed identity during the move")
					}
					listed(seen, api.OpMove, folder)
				}
			}
			req := api.AcceptRequest{Key: api.NewKey(), Seq: seen.Seq, Base: seen.Base}
			if c.pickOther {
				listed(seen, api.OpPut, picked)
				req.Only = []string{picked.ID}
			}
			if c.remove != "" {
				remove(stat(on, c.remove))
			} else {
				other = putFile(t, drive, other.Path, "after\n", other.Rev)
				updated, err := a.UpdateDraft(bg, draft.ID)
				must(t, err)
				if updated.Seq <= seen.Seq || updated.Base != other.Rev {
					t.Fatal("the unrelated edit did not advance the draft")
				}
				check(on, other, "after\n")
			}

			before := seq(drive)
			done, err := a.AcceptDraft(bg, draft.ID, req)
			if c.remove != "" && !c.pickOther {
				if api.CodeOf(err) != api.CodeStale {
					t.Errorf("accepted %+v, %v, want stale", done, err)
				}
				check(drive, file, text)
				if from != "." {
					check(drive, parent, "")
				}
				if seq(drive) != before {
					t.Fatal("stale acceptance changed the drive")
				}
				seen, err = a.UpdateDraft(bg, draft.ID)
				must(t, err)
				listed(seen, api.OpDelete, old)
				req = api.AcceptRequest{Key: api.NewKey(), Seq: seen.Seq, Base: seen.Base}
				done, err = a.AcceptDraft(bg, draft.ID, req)
			}
			must(t, err)
			want := len(seen.Changed)
			if c.pickOther {
				want = 1
			}
			if done.Accepted != want || done.Seq != before+1 || len(done.Left) != 0 {
				t.Fatalf("unexpected acceptance: %+v", done)
			}
			replay, err := a.AcceptDraft(bg, draft.ID, req)
			must(t, err)
			if !reflect.DeepEqual(replay, done) || seq(drive) != done.Seq {
				t.Fatalf("receipt %+v, replay %+v", done, replay)
			}
			if c.pickOther {
				check(drive, picked, "chosen\n")
				check(drive, parent, "")
				check(drive, file, text)
				return
			}
			if _, err := drive.StatID(bg, file.ID); api.CodeOf(err) != api.CodeNotFound {
				t.Fatalf("original file after acceptance: %v", err)
			}
			if _, err := drive.Stat(bg, c.file); api.CodeOf(err) != api.CodeNotFound {
				t.Fatalf("old path after acceptance: %v", err)
			}
			if c.remove == "" {
				check(drive, next, text)
				check(drive, other, "after\n")
				return
			}
			if _, err := drive.Stat(bg, c.remove); api.CodeOf(err) != api.CodeNotFound {
				t.Fatalf("withdrawn replacement after acceptance: %v", err)
			}
			if from != "." && c.remove != to {
				check(drive, folder, "")
			}
		})
	}
}
