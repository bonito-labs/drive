package store

import (
	"fmt"
	"maps"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestLatestBatch(t *testing.T) {
	t.Parallel()
	s, owner, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	first := save(t, d, "team/one/file", 0, text("one"))
	_, writer := agent(t, owner, d, "team", 0)
	second := save(t, writer, "team/two/file", 0, text("two"))
	gone := save(t, d, "old/sub/file", 0, text("gone"))
	old := entry(t, d, "old")
	apply(t, d, api.Op{Kind: api.OpDelete, ID: old.ID, Base: old.Rev})
	empty := apply(t, d, api.Op{Kind: api.OpMkdir, Path: "empty"})

	// Moving a folder into team does not let the writer see its earlier change.
	save(t, d, "private/file", 0, text("private"))
	moved := entry(t, d, "private")
	apply(t, d, api.Op{Kind: api.OpMove, ID: moved.ID, Base: moved.Rev, To: "team/moved"})

	// A draft has a change of its own in one folder and inherits the other.
	info, err := d.Info(bg)
	must(t, err)
	dr, err := owner.CreateDraft(bg, info.ID, api.DraftRequest{Name: "try"})
	must(t, err)
	draft, err := owner.Open(bg, dr.ID)
	must(t, err)
	save(t, draft, "team/one/new", 0, text("new"))

	ids := []string{second.Parent, old.ID, "ent_missing", first.Parent, gone.Parent, empty.ID, first.Parent, moved.ID}
	for name, on := range map[string]api.Drive{"drive": d, "team": writer, "draft": draft} {
		drive := on.(*Drive)
		want := map[string]Touch{}
		for _, id := range ids {
			one, err := drive.Latest(bg, []string{id})
			must(t, err)
			maps.Copy(want, one)
		}
		got, err := drive.Latest(bg, ids)
		must(t, err)
		if !maps.Equal(got, want) {
			t.Errorf("%s: got %+v, want %+v", name, got, want)
		}
	}
}

func BenchmarkLatest(b *testing.B) {
	s, _, d := owned(b, b.TempDir(), nil)
	defer s.Close()
	var ids []string
	for i := range maxLatest {
		e := save(b, d, fmt.Sprintf("folder-%d/file", i), 0, text("x"))
		ids = append(ids, e.Parent)
	}
	drive := d.(*Drive)
	for _, n := range []int{1, 20, maxLatest} {
		b.Run(fmt.Sprintf("folders=%d", n), func(b *testing.B) {
			for b.Loop() {
				got, err := drive.Latest(b.Context(), ids[:n])
				if err != nil || len(got) != n {
					b.Fatalf("got %d folders, want %d: %v", len(got), n, err)
				}
			}
		})
	}
}
