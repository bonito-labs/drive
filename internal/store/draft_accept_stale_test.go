package store

import (
	"maps"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// An old review never lands what it did not show. If something picked was taken
// back or its conflict was settled since, nothing lands. What was not picked
// does not matter, and accepting everything needs a review of the last edit.
func TestAcceptOnlyWhatTheReviewShowed(t *testing.T) {
	t.Parallel()
	drop := func(d *dailyDraft, p string) {
		d.Helper()
		e := d.stat(d.on, p)
		if e.Kind == api.Folder {
			info, err := d.on.Info(bg)
			must(d.T, err)
			e.Rev = info.Seq
		}
		d.do(d.on, api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
	}
	mkdir := func(d *dailyDraft, p string) { d.Helper(); d.do(d.on, api.Op{Kind: api.OpMkdir, Path: p}) }
	list := func(d *dailyDraft) map[string]string {
		d.Helper()
		page, err := d.drive.List(bg, api.ListOptions{Recursive: true})
		must(d.T, err)
		all := map[string]string{}
		for _, e := range page.Entries {
			all[e.Path] = e.ID + " " + e.CID
		}
		return all
	}
	var side string // where the conflict copy is
	conflict := func(d *dailyDraft) {
		d.Helper()
		d.write(d.on, "a.txt", "mine\n")
		d.write(d.drive, "a.txt", "theirs\n")
		r := d.review(1)
		if r.Changed[0].Conflict == nil {
			d.Fatalf("no conflict: %+v", r.Changed[0])
		}
		side = r.Changed[0].Conflict.Path
	}
	both := func(d *dailyDraft) { conflict(d); d.write(d.on, "b.txt", "edited\n") }
	moved := func(d *dailyDraft) { d.move(d.on, "docs/c.txt", "tmp/c.txt") }
	out := func(d *dailyDraft) { d.move(d.on, "docs/keep.txt", "keep.txt"); drop(d, "docs") }
	settle := func(d *dailyDraft) { drop(d, side) }
	dropped := func(d *dailyDraft) { both(d); drop(d, "a.txt") }
	keep := func(d *dailyDraft) { d.move(d.on, side, "kept.txt") }
	land := func(d *dailyDraft) {
		d.Helper()
		r, err := d.a.UpdateDraft(bg, d.id)
		must(d.T, err)
		d.accept(r, 1, 0, d.stat(d.on, "kept.txt").ID)
	}

	const theirs, mine = "theirs\n", "mine\n"
	for _, c := range []struct {
		name        string
		files       []string
		work, after func(d *dailyDraft)
		pick        []string // paths in the review, or none for everything
		stale       bool
		left        int
		want        map[string]string // on the drive after it was accepted
	}{
		{name: "move, its new folder went", files: []string{"docs/c.txt"}, work: func(d *dailyDraft) { mkdir(d, "tmp"); moved(d) },
			after: func(d *dailyDraft) { drop(d, "tmp") }, pick: []string{"tmp/c.txt"}, stale: true},
		{name: "move, its old folder went", files: []string{"docs/c.txt", "tmp/x.txt"}, work: moved,
			after: func(d *dailyDraft) { drop(d, "tmp") }, pick: []string{"tmp/c.txt"}, stale: true},
		{name: "move, everything", files: []string{"docs/c.txt", "tmp/x.txt"}, work: moved,
			after: func(d *dailyDraft) { drop(d, "tmp") }, stale: true},

		{name: "deleted folder, what was kept went", files: []string{"docs/keep.txt", "docs/z.txt"}, work: out,
			after: func(d *dailyDraft) { drop(d, "keep.txt") }, pick: []string{"docs"}, stale: true},
		{name: "deleted folder and what was kept", files: []string{"docs/keep.txt", "docs/z.txt"}, work: out,
			after: func(d *dailyDraft) { drop(d, "keep.txt") }, pick: []string{"docs", "keep.txt"}, stale: true},
		{name: "deleted folder, everything", files: []string{"docs/keep.txt", "docs/z.txt"}, work: out,
			after: func(d *dailyDraft) { drop(d, "keep.txt") }, stale: true},

		{name: "conflict settled", files: []string{"a.txt"}, work: conflict, after: settle, pick: []string{"a.txt"}, stale: true},
		{name: "conflict settled, with another", files: []string{"a.txt", "b.txt"}, work: both, after: settle, pick: []string{"a.txt", "b.txt"}, stale: true},
		{name: "conflict settled, everything", files: []string{"a.txt", "b.txt"}, work: both, after: settle, stale: true},
		{name: "conflict settled with a folder", files: []string{"a.txt"}, work: conflict, after: func(d *dailyDraft) {
			mkdir(d, "aside")
			d.move(d.on, side, "aside/copy.txt")
			drop(d, "aside")
		}, pick: []string{"a.txt"}, stale: true},
		{name: "deleted file, its copy took its place", files: []string{"a.txt"}, work: func(d *dailyDraft) { conflict(d); drop(d, "a.txt") },
			after: func(d *dailyDraft) { d.move(d.on, side, "a.txt") }, pick: []string{"a.txt"}, stale: true},

		{name: "deleted file, its copy was accepted", files: []string{"a.txt", "b.txt"}, work: dropped,
			after: func(d *dailyDraft) { keep(d); land(d) }, pick: []string{"a.txt", "b.txt"}, stale: true},
		{name: "deleted file, reviewed with its copy kept", files: []string{"a.txt", "b.txt"}, work: func(d *dailyDraft) { dropped(d); keep(d) },
			after: land, pick: []string{"a.txt"}, want: map[string]string{"b.txt": "line\n", "kept.txt": theirs}},
		{name: "another file's copy was accepted", files: []string{"a.txt", "b.txt"}, work: dropped,
			after: func(d *dailyDraft) { keep(d); land(d) }, pick: []string{"b.txt"},
			want: map[string]string{"a.txt": theirs, "b.txt": "edited\n", "kept.txt": theirs}},

		{name: "conflict still open", files: []string{"a.txt", "b.txt"}, work: both,
			after: func(d *dailyDraft) { d.write(d.on, "later.txt", mine) }, pick: []string{"a.txt", "b.txt"}, left: 1,
			want: map[string]string{"a.txt": theirs, "b.txt": "edited\n"}},
		{name: "conflict settled before the review", files: []string{"a.txt"}, work: func(d *dailyDraft) { conflict(d); settle(d) },
			after: func(d *dailyDraft) { d.write(d.on, "later.txt", mine) }, pick: []string{"a.txt"},
			want: map[string]string{"a.txt": mine}},
		{name: "drive's version taken, unused copy went", files: []string{"a.txt"}, work: func(d *dailyDraft) {
			conflict(d)
			d.write(d.on, "a.txt", theirs)
			d.move(d.on, "a.txt", "new.txt")
		}, after: settle, pick: []string{"new.txt"}, want: map[string]string{"new.txt": theirs}},
		{name: "another conflict settled", files: []string{"a.txt", "b.txt"}, work: both, after: settle, pick: []string{"b.txt"},
			want: map[string]string{"a.txt": theirs, "b.txt": "edited\n"}},
		{name: "another taken back", files: []string{"docs/c.txt", "tmp/x.txt", "b.txt"}, work: func(d *dailyDraft) { moved(d); d.write(d.on, "b.txt", "edited\n") },
			after: func(d *dailyDraft) { drop(d, "tmp") }, pick: []string{"b.txt"},
			want: map[string]string{"docs": "", "docs/c.txt": "line\n", "tmp": "", "tmp/x.txt": "line\n", "b.txt": "edited\n"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newDailyDraft(t, c.files...)
			c.work(d)
			seen, err := d.a.UpdateDraft(bg, d.id)
			must(t, err)
			req := api.AcceptRequest{Key: api.NewKey(), Seq: seen.Seq, Base: seen.Base, Opening: seen.Opening}
			for _, p := range c.pick {
				for _, change := range seen.Changed {
					if change.Entry.Path == p {
						req.Only = append(req.Only, change.Entry.ID)
					}
				}
			}
			if len(req.Only) != len(c.pick) {
				t.Fatalf("%v is not in the review: %+v", c.pick, seen.Changed)
			}
			c.after(d)
			d.write(d.drive, "unrelated.txt", "u\n")
			before := list(d)

			done, err := d.a.AcceptDraft(bg, d.id, req)
			if c.stale {
				if api.CodeOf(err) != api.CodeStale {
					t.Errorf("accepted %+v, %v, want stale", done, err)
				}
				if now := list(d); !maps.Equal(now, before) {
					t.Errorf("the drive changed from %v to %v", before, now)
				}
				if t.Failed() {
					return
				}
				fresh, err := d.a.UpdateDraft(bg, d.id)
				must(t, err)
				d.accept(fresh, len(fresh.Changed), 0)
				return
			}
			must(t, err)
			if done.Accepted != len(c.pick)-c.left || len(done.Left) != c.left {
				t.Fatalf("accepted %+v", done)
			}
			c.want["unrelated.txt"] = "u\n"
			now := list(d)
			for p, text := range c.want {
				if now[p] == "" {
					t.Errorf("%s is not on the drive", p)
				} else if text != "" {
					d.reads(d.drive, p, text)
				}
			}
			if len(now) != len(c.want) {
				t.Errorf("the drive has %v", now)
			}
		})
	}
}
