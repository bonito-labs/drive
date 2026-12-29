package store

import (
	"reflect"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestDraftAcceptReplacedPath(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, path, file  string
		remove, pickOther bool
	}{
		{"file removed after review", "a.txt", "a.txt", true, false},
		{"folder removed after review", "docs", "docs/a.txt", true, false},
		{"replacement still there", "a.txt", "a.txt", false, false},
		{"only another change picked", "a.txt", "a.txt", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			a, drive := person(t, fresh(t))
			const text = "same bytes\n"
			file := putFile(t, drive, c.file, text, 0)
			old, err := drive.Stat(bg, c.path)
			must(t, err)
			info, err := drive.Info(bg)
			must(t, err)
			draft, err := a.CreateDraft(bg, info.ID, api.DraftRequest{Name: "work"})
			must(t, err)
			on, err := a.Open(bg, draft.ID)
			must(t, err)
			remove := func(e api.Entry) {
				t.Helper()
				if e.Kind == api.Folder {
					now, err := on.Info(bg)
					must(t, err)
					e.Rev = now.Seq
				}
				apply(t, on, api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
			}
			check := func(d api.Drive, e api.Entry, content string) {
				t.Helper()
				got, err := d.Stat(bg, e.Path)
				must(t, err)
				if got.ID != e.ID || got.Path != e.Path || got.Kind != e.Kind {
					t.Fatalf("got %+v, want %+v", got, e)
				}
				if e.Kind == api.File {
					reads(t, d, e.ID, 0, []byte(content))
				}
			}
			remove(old)
			next := putFile(t, on, c.file, text, 0)
			replacement, err := on.Stat(bg, c.path)
			must(t, err)
			if old.ID == replacement.ID || file.ID == next.ID {
				t.Fatal("the replacement must have a new ID")
			}
			check(on, next, text)
			var only []string
			if c.pickOther {
				only = []string{putFile(t, on, "picked.txt", "picked\n", 0).ID}
			}
			seen, err := a.UpdateDraft(bg, draft.ID)
			must(t, err)
			var deleted, added bool
			for _, change := range seen.Changed {
				if change.Entry.Path == c.path {
					deleted = deleted || change.Kind == api.OpDelete && change.Entry.ID == old.ID
					added = added || change.Kind != api.OpDelete && change.Entry.ID == replacement.ID
				}
			}
			if !deleted || !added {
				t.Fatalf("review missing the replacement: %+v", seen.Changed)
			}
			if c.remove {
				remove(replacement)
			}
			later := putFile(t, drive, "unrelated.txt", "later\n", 0)
			req := api.AcceptRequest{Key: api.NewKey(), Seq: seen.Seq, Base: seen.Base, Only: only}
			done, err := a.AcceptDraft(bg, draft.ID, req)
			if c.remove && !c.pickOther {
				if api.CodeOf(err) != api.CodeStale {
					t.Errorf("accepted %+v, %v, want stale", done, err)
				}
				if old.Kind == api.Folder {
					check(drive, old, "")
				}
				check(drive, file, text)
				check(drive, later, "later\n")
				seen, err = a.UpdateDraft(bg, draft.ID)
				must(t, err)
				if len(seen.Changed) != 1 || seen.Changed[0].Kind != api.OpDelete ||
					seen.Changed[0].Entry.ID != old.ID || seen.Changed[0].Entry.Path != c.path {
					t.Fatalf("after another look: %+v", seen.Changed)
				}
				req = api.AcceptRequest{Key: api.NewKey(), Seq: seen.Seq, Base: seen.Base}
				done, err = a.AcceptDraft(bg, draft.ID, req)
			}
			must(t, err)
			want := 1
			if !c.remove {
				want = 2
			}
			if done.Accepted != want || done.Seq != later.Rev+1 || len(done.Left) != 0 {
				t.Fatalf("accepted %+v", done)
			}
			replay, err := a.AcceptDraft(bg, draft.ID, req)
			must(t, err)
			info, err = drive.Info(bg)
			must(t, err)
			if !reflect.DeepEqual(replay, done) || info.Seq != done.Seq {
				t.Fatalf("receipt %+v, replay %+v, drive at %d", done, replay, info.Seq)
			}
			check(drive, later, "later\n")
			switch {
			case c.pickOther:
				check(drive, old, text)
				reads(t, drive, only[0], 0, []byte("picked\n"))
			case !c.remove:
				check(drive, next, text)
			default:
				if _, err := drive.Stat(bg, c.path); api.CodeOf(err) != api.CodeNotFound {
					t.Fatalf("after a fresh accept, %s: %v", c.path, err)
				}
			}
		})
	}
}
