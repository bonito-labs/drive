package store

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestDraftCopyWithChangedExecStays(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		exec, flips bool // of the file on the drive; whether someone flips that of the copy
	}{
		{"set", false, true},
		{"cleared", true, true},
		{"untouched plain", false, false},
		{"untouched executable", true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			s, a, d := owned(t, t.TempDir(), nil)
			defer s.Close()
			put := func(on api.Drive, op api.Op, data string) api.Entry {
				t.Helper()
				op.Kind, op.Content = api.OpPut, text(data)
				r, err := on.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
				if err != nil {
					t.Fatal(err)
				}
				return r.Results[0].Entry
			}
			stat := func(on api.Drive, id string) api.Entry {
				t.Helper()
				e, err := on.StatID(bg, id)
				if err != nil {
					t.Fatal(err)
				}
				return e
			}
			theirs := put(d, api.Op{Path: "a.bin", Exec: test.exec}, "\x00x=1\n")
			draft, on := drafted(t, a, d, "x")
			e, err := on.Stat(bg, "a.bin")
			if err != nil {
				t.Fatal(err)
			}
			mine := put(on, api.Op{ID: e.ID, Base: e.Rev, Exec: test.exec}, "\x00x=mine\n")

			// update returns the draft's seq and the copy that the review names.
			update := func(data string) (int64, api.Entry) {
				t.Helper()
				r, err := a.UpdateDraft(bg, draft.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range r.Changed {
					if c.Entry.ID != mine.ID || c.Conflict == nil {
						continue
					}
					if c.Conflict.Exec != test.exec {
						t.Fatalf("copy has exec %v, want %v", c.Conflict.Exec, test.exec)
					}
					reads(t, on, c.Conflict.ID, 0, []byte(data))
					return r.Seq, *c.Conflict
				}
				t.Fatalf("no conflict in %+v", r.Changed)
				return 0, api.Entry{}
			}
			same := func(got, want api.Entry, data string) {
				t.Helper()
				if got.ID != want.ID || got.Path != want.Path || got.CID != want.CID || got.Exec != want.Exec || got.Rev != want.Rev {
					t.Fatalf("got %+v, want %+v", got, want)
				}
				reads(t, on, got.ID, 0, []byte(data))
			}
			files := func(want int) {
				t.Helper()
				page, err := on.List(bg, api.ListOptions{})
				if err != nil || len(page.Entries) != want {
					t.Fatalf("got %+v %v, want %d files", page.Entries, err, want)
				}
			}

			theirs = put(d, api.Op{Path: "a.bin", Base: theirs.Rev, Exec: test.exec}, "\x00x=2\n")
			_, copied := update("\x00x=2\n")
			files(2)
			var kept api.Entry
			want := 2
			if test.flips {
				kept = put(on, api.Op{ID: copied.ID, Base: copied.Rev, Exec: !test.exec}, "\x00x=2\n")
				kept = stat(on, kept.ID)
				want = 3
			}

			theirs = put(d, api.Op{Path: "a.bin", Base: theirs.Rev, Exec: test.exec}, "\x00x=3\n")
			seq, newer := update("\x00x=3\n")
			if test.flips {
				same(stat(on, copied.ID), kept, "\x00x=2\n")
				if newer.ID == copied.ID || newer.Path == copied.Path {
					t.Fatalf("got %+v, want a copy beside %+v", newer, copied)
				}
			} else if newer.ID != copied.ID || newer.Path != copied.Path {
				t.Fatalf("got %+v, want %+v refreshed", newer, copied)
			}
			same(stat(on, mine.ID), mine, "\x00x=mine\n")
			files(want)

			again, still := update("\x00x=3\n")
			if again != seq {
				t.Fatalf("draft moved from %d to %d", seq, again)
			}
			same(still, newer, "\x00x=3\n")
			files(want)

			put(d, api.Op{Path: "a.bin", Base: theirs.Rev, Exec: test.exec}, "\x00x=4\n")
			_, last := update("\x00x=4\n")
			if last.ID != newer.ID || last.Path != newer.Path {
				t.Fatalf("got %+v, want %+v refreshed", last, newer)
			}
			if test.flips {
				same(stat(on, copied.ID), kept, "\x00x=2\n")
			}
			same(stat(on, mine.ID), mine, "\x00x=mine\n")
			files(want)
			sound(t, s)
		})
	}
}
