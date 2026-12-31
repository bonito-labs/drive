package apitest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// SignIn returns the account of someone who has a role in the drive under test.
// Grants limit what the access may do, as for a token.
type SignIn func(t *testing.T, who api.Actor, role api.Role, grants ...api.Grant) api.Account

// RunDrafts checks an implementation of api.Drafts. fresh makes a server with
// one empty drive and returns the id of the drive.
func RunDrafts(t *testing.T, fresh func(t *testing.T) (string, SignIn)) {
	for _, c := range []struct {
		name string
		run  func(d *drafting)
	}{
		{"AcceptIsOneCommit", acceptIsOneCommit},
		{"AcceptMerges", acceptMerges},
		{"ConflictsStayInTheDraft", conflictsStay},
		{"AcceptSome", acceptSome},
		{"AcceptWhatWasLookedAt", acceptWhatWasLookedAt},
		{"FoldersOnBothSides", foldersOnBothSides},
		{"AcceptKeepsPathsShortEnough", acceptKeepsPathsShort},
		{"UpdateIsNotTheDraftsWork", updateIsNotWork},
		{"DropAndReopen", dropAndReopen},
		{"DraftOfAFolder", draftOfAFolder},
		{"WhatLeavesTheFolder", whatLeavesTheFolder},
		{"WhatAReviewShows", whatAReviewShows},
		{"ConflictsEnd", conflictsEnd},
		{"DeletesTheDriveKeeps", deletesTheDriveKeeps},
		{"DeletesInWhatWasMovedOut", deletesInWhatWasMovedOut},
		{"WhatLeftAndIsGone", whatLeftAndIsGone},
		{"FoldersMovedInADeletedOne", foldersMovedInADeletedOne},
		{"BackInAFolderThatComesBack", backInAFolderThatComesBack},
		{"FolderThatBothBringBack", folderThatBothBringBack},
		{"CopiesWithANewName", copiesWithANewName},
		{"LongUpdates", longUpdates},
		{"PlacesNobodyLookedAt", placesNobodyLookedAt},
		{"OnlyThoseWhoWrote", onlyThoseWhoWrote},
		{"SeveralSessions", severalSessions},
		{"BeforeAFolderWasShared", beforeAFolderWasShared},
		{"WhoMayDoWhat", whoMayDoWhat},
		{"DraftNames", draftNames},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute) // only against a hang: LongUpdates takes minutes with -race on a slow machine
			defer cancel()
			id, in := fresh(t)
			d := &drafting{id: id, in: in, boss: in(t, ada, api.Editor)}
			d.harness = d.open(t, ctx, d.boss, id)
			c.run(d)
		})
	}
}

// drafting is a drive as Ada has it, and what the drafts of it need.
type drafting struct {
	*harness
	id   string
	in   SignIn
	boss api.Account
}

func (d *drafting) open(t *testing.T, ctx context.Context, a api.Account, name string) *harness {
	t.Helper()
	on, err := a.Open(ctx, name)
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	return &harness{T: t, ctx: ctx, Drive: on}
}

func drafts(a api.Account) api.Drafts { return a.(api.Drafts) }

// draft makes one and gives it to Bob's agent, who can do nothing but work in it.
func (d *drafting) draft(name, folder string) (api.Draft, *harness) {
	d.Helper()
	made, err := drafts(d.boss).CreateDraft(d.ctx, d.id, api.DraftRequest{Name: name, Folder: folder})
	if err != nil {
		d.Fatal(err)
	}
	agent := d.in(d.T, bob, api.Editor, api.Grant{Drive: made.ID, Write: true})
	on := d.open(d.T, d.ctx, agent, made.ID)
	on.key = 5000
	return made, on
}

func (d *drafting) review(draft api.Draft) api.DraftReview {
	d.Helper()
	r, err := drafts(d.boss).UpdateDraft(d.ctx, draft.ID)
	if err != nil {
		d.Fatal(err)
	}
	return r
}

func (d *drafting) accept(r api.DraftReview, only ...string) (api.Acceptance, error) {
	return drafts(d.boss).AcceptDraft(d.ctx, r.ID, api.AcceptRequest{Key: api.NewKey(), Seq: r.Seq, Base: r.Base, Only: only})
}

func (d *drafting) accepted(r api.DraftReview, count, left int, only ...string) api.Acceptance {
	d.Helper()
	done, err := d.accept(r, only...)
	if err != nil {
		d.Fatal(err)
	}
	if done.Accepted != count || len(done.Left) != left || done.Left == nil {
		d.Fatalf("accepted %d and left %+v, want %d and %d", done.Accepted, done.Left, count, left)
	}
	return done
}

func kinds(r api.DraftReview) string {
	var all []string
	for _, c := range r.Changed {
		all = append(all, string(c.Kind)+" "+c.Entry.Path)
	}
	return strings.Join(all, ", ")
}

func (h *harness) stat(p string) api.Entry {
	h.Helper()
	e, err := h.Stat(h.ctx, p)
	if err != nil {
		h.Fatalf("stat %s: %v", p, err)
	}
	return e
}

func (h *harness) move(from, to string) {
	h.Helper()
	e := h.stat(from)
	h.must(api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to})
}

// remove deletes a file, or a folder with all that is in it now.
func (h *harness) remove(p string) {
	h.Helper()
	e := h.stat(p)
	if e.Kind == api.Folder {
		e.Rev = h.seq()
	}
	h.must(api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
}

func (h *harness) everything() string {
	h.Helper()
	var all []string
	for _, p := range h.paths(api.ListOptions{Recursive: true}) {
		e := h.stat(p)
		all = append(all, p+" "+e.ID+" "+e.CID)
	}
	return strings.Join(all, "\n")
}

func acceptIsOneCommit(d *drafting) {
	edited := d.write("docs/plan.md", "one\n")
	moved := d.write("docs/old.txt", "keep me")
	dead := d.write("docs/dead.txt", "x")
	trashed := d.write("back.txt", "y")
	trashed = d.must(api.Op{Kind: api.OpDelete, ID: trashed.ID, Base: trashed.Rev})[0].Entry
	before, was := d.seq(), d.everything()

	draft, on := d.draft("cleanup", "")
	d.want(draft.Seq, before)
	d.want(draft.Drive, d.id)
	d.want(draft.Creator.User, ada.User)
	d.want(on.everything(), was)
	info, err := on.Info(d.ctx)
	d.want(err, nil)
	d.want(info.Draft, d.id)
	d.want(info.Forked, before)

	source, err := on.Commit(d.ctx, api.CommitRequest{Key: "k", Session: "s-1", Reads: []api.Read{{ID: moved.ID, Rev: moved.Rev}}, Ops: []api.Op{put("docs/plan.md", "one\ntwo\n", edited.Rev)}})
	d.want(err, nil)
	d.want(source.Seq, before+1)
	on.must(api.Op{Kind: api.OpMove, ID: moved.ID, Base: moved.Rev, To: "new/name.txt"})
	on.must(api.Op{Kind: api.OpDelete, ID: dead.ID, Base: dead.Rev})
	back := api.Op{Kind: api.OpRestore, ID: trashed.ID, Base: trashed.Rev}
	on.refused(api.CodeNotFound, back) // access to only the draft does not reach what was gone before it
	whole := d.open(d.T, d.ctx, d.in(d.T, bob, api.Editor, api.Grant{Drive: d.id, Write: true}), draft.ID)
	whole.key = 7000
	whole.must(back)
	on.write("fresh.bin", "\x00\x01")
	d.want(d.everything(), was)
	d.want(d.seq(), before)

	r := d.review(draft)
	d.want(kinds(r), "restore back.txt, delete docs/dead.txt, put docs/plan.md, put fresh.bin, mkdir new, move new/name.txt")
	d.want(r.Changes, 6)
	d.want(r.Changed[2].Was.Rev, edited.Rev)
	done := d.accepted(r, 6, 0)
	d.want(done.Seq, before+1)
	d.want(d.seq(), before+1)
	d.want(d.everything(), on.everything())
	d.want(d.read("docs/plan.md"), "one\ntwo\n")

	c, err := d.CommitAt(d.ctx, done.Seq)
	d.want(err, nil)
	d.want(c.Actor.Label, bob.Label)
	d.want(c.Actor.Session, bob.Session)
	d.want(c.Reads, []api.Read{{ID: moved.ID, Rev: moved.Rev}})
	if c.Accepted == nil || c.Accepted.By.User != ada.User || c.Accepted.Draft != draft.ID || c.Accepted.Name != "cleanup" || len(c.Accepted.Writers) != 0 {
		d.Fatalf("accepted %+v", c.Accepted)
	}
	page, err := d.History(d.ctx, api.HistoryOptions{Session: "s-1"})
	d.want(err, nil)
	d.want(len(page.Changes), 6)
	d.want(page.Changes[0].Draft, "cleanup")

	again := d.review(draft)
	d.want(len(again.Changed), 0)
	d.accepted(again, 0, 0)
	on.write("docs/plan.md", "one\ntwo\nthree\n")
	d.accepted(d.review(draft), 1, 0)
	d.want(d.read("docs/plan.md"), "one\ntwo\nthree\n")
}

func acceptMerges(d *drafting) {
	d.write("a.md", "first\n\nsecond\n\nthird\n")
	d.write("moved.md", "body\n")
	draft, on := d.draft("x", "")
	on.write("a.md", "FIRST\n\nsecond\n\nthird\n")
	on.write("moved.md", "body\nmore\n")
	d.write("a.md", "first\n\nsecond\n\nTHIRD\n")
	d.move("moved.md", "docs/moved.md")
	d.write("other.md", "new")

	r, err := drafts(d.boss).ReviewDraft(d.ctx, draft.ID)
	d.want(err, nil)
	d.want(r.Behind, 3)
	r = d.review(draft)
	d.want(r.Behind, 0)
	d.want(kinds(r), "put a.md, put docs/moved.md")
	d.want(on.read("other.md"), "new")
	d.accepted(r, 2, 0)
	d.want(d.read("a.md"), "FIRST\n\nsecond\n\nTHIRD\n")
	d.want(d.read("docs/moved.md"), "body\nmore\n")
}

func conflictsStay(d *drafting) {
	d.write("a.txt", "line\n")
	d.write("b.txt", "b\n")
	draft, on := d.draft("x", "")
	on.write("a.txt", "from the draft\n")
	on.write("b.txt", "edited\n")
	d.write("a.txt", "from the drive\n")

	r := d.review(draft)
	d.want(len(r.Changed), 2)
	c := r.Changed[0]
	if c.Entry.Path != "a.txt" || c.Conflict == nil || c.Reason == "" {
		d.Fatalf("%+v", c)
	}
	d.want(on.read("a.txt"), "from the draft\n")
	d.want(on.readRev(c.Conflict.ID, 0), "from the drive\n")
	done := d.accepted(r, 1, 1)
	d.want(done.Left[0].Entry.Path, "a.txt")
	d.want(strings.Contains(done.Left[0].Reason, c.Conflict.Path), true)
	d.want(d.read("a.txt"), "from the drive\n")
	d.want(d.read("b.txt"), "edited\n")
	d.want(len(d.paths(api.ListOptions{})), 2)

	on.write("a.txt", "from both\n")
	copied, err := on.StatID(d.ctx, c.Conflict.ID)
	d.want(err, nil)
	on.must(api.Op{Kind: api.OpDelete, ID: copied.ID, Base: copied.Rev})
	d.accepted(d.review(draft), 1, 0)
	d.want(d.read("a.txt"), "from both\n")
	d.want(len(d.paths(api.ListOptions{})), 2)
}

func acceptSome(d *drafting) {
	d.write("a.txt", "a")
	draft, on := d.draft("x", "")
	on.write("a.txt", "A")
	one := on.write("new/deep/one.txt", "1")
	on.write("new/two.txt", "2")
	r := d.review(draft)
	d.want(kinds(r), "put a.txt, mkdir new, mkdir new/deep, put new/deep/one.txt, put new/two.txt")
	d.accepted(r, 3, 0, one.ID)
	d.want(d.paths(api.ListOptions{Recursive: true}), []string{"a.txt", "new", "new/deep", "new/deep/one.txt"})
	d.want(d.read("a.txt"), "a")
	r = d.review(draft)
	d.want(kinds(r), "put a.txt, put new/two.txt")

	// What was moved out of a deleted folder keeps the folder there.
	d.write("old/keep.txt", "k")
	d.write("old/junk.txt", "j")
	d.review(draft)
	on.move("old/keep.txt", "keep.txt")
	on.remove("old")
	r = d.review(draft)
	at := slices.IndexFunc(r.Changed, func(c api.DraftChange) bool { return c.Kind == api.OpDelete })
	done := d.accepted(r, 0, 1, r.Changed[at].Entry.ID)
	d.want(done.Seq, 0)
	d.want(done.Left[0].Reason != "", true)
	d.want(d.read("old/keep.txt"), "k")
	d.accepted(r, 4, 0)
	d.want(d.paths(api.ListOptions{}), []string{"a.txt", "keep.txt", "new"})
}

func acceptWhatWasLookedAt(d *drafting) {
	d.write("a.txt", "a\n")
	b := d.write("b.txt", "b\n")
	draft, on := d.draft("x", "")
	on.write("a.txt", "a\nseen\n")
	on.write("b.txt", "b\nseen\n")
	r := d.review(draft)
	on.write("a.txt", "a\nnot seen\n")
	_, err := d.accept(r)
	d.code(err, api.CodeStale)
	d.want(d.read("a.txt"), "a\n")
	d.accepted(r, 1, 0, b.ID) // that one is as it was
	for _, at := range [][2]int64{{1 << 62, r.Base}, {r.Seq, 1 << 62}} {
		ahead := r
		ahead.Seq, ahead.Base = at[0], at[1]
		_, err = d.accept(ahead)
		d.code(err, api.CodeStale)
	}

	r = d.review(draft)
	d.write("a.txt", "zero\na\n")
	_, err = d.accept(r)
	d.code(err, api.CodeStale)
	d.want(d.read("a.txt"), "zero\na\n")
	r = d.review(draft)
	d.write("unrelated.txt", "u")
	req := api.AcceptRequest{Key: "once", Seq: r.Seq, Base: r.Base, Message: "why"}
	first, err := drafts(d.boss).AcceptDraft(d.ctx, draft.ID, req)
	d.want(err, nil)
	d.want(d.read("a.txt"), "zero\na\nnot seen\n")
	on.write("a.txt", "later\n")
	again, err := drafts(d.boss).AcceptDraft(d.ctx, draft.ID, req)
	d.want(err, nil)
	d.want(again, first)
	req.Seq++
	_, err = drafts(d.boss).AcceptDraft(d.ctx, draft.ID, req)
	d.code(err, api.CodeKeyReused)
	d.want(d.read("a.txt"), "zero\na\nnot seen\n")
	c, err := d.CommitAt(d.ctx, first.Seq)
	d.want(err, nil)
	d.want(c.Message, "why")
	_, err = drafts(d.boss).AcceptDraft(d.ctx, draft.ID, api.AcceptRequest{})
	d.code(err, api.CodeInvalid)
	_, err = d.accept(d.review(draft), "ent_none")
	d.code(err, api.CodeStale)
}

func foldersOnBothSides(d *drafting) {
	inside := d.write("work/a.txt", "a\n")
	d.write("gone/kept.txt", "k\n")
	d.write("gone/dropped.txt", "x\n")
	d.write("tidy/old.txt", "o\n")
	draft, on := d.draft("x", "")
	on.write("work/a.txt", "a\nedited\n")
	on.write("work/new.txt", "n\n")
	on.write("gone/kept.txt", "k\nedited\n")
	on.remove("tidy")
	d.move("work", "Projects")
	d.remove("gone")
	d.write("tidy/news.txt", "written while the draft was open\n")

	d.accepted(d.review(draft), 4, 0)
	d.want(d.paths(api.ListOptions{Recursive: true}), []string{"Projects", "Projects/a.txt", "Projects/new.txt", "gone", "gone/kept.txt", "tidy", "tidy/news.txt", "tidy/old.txt"})
	d.want(d.read("Projects/a.txt"), "a\nedited\n")
	d.want(d.read("gone/kept.txt"), "k\nedited\n")
	d.want(d.stat("Projects/a.txt").ID, inside.ID)
}

// Each side is short enough by itself, and what they make together is not.
func acceptKeepsPathsShort(d *drafting) {
	d.write("work/a.txt", "a\n")
	d.write(long("old", names.MaxPath), "old")
	draft, on := d.draft("x", "")
	old := on.stat("old")
	on.refused(api.CodeBadName, api.Op{Kind: api.OpMove, ID: old.ID, Base: old.Rev, To: "older"})
	deep := on.write(long("work", names.MaxPath), "deep")
	work := on.stat("work")
	on.refused(api.CodeBadName, api.Op{Kind: api.OpMove, ID: work.ID, Base: work.Rev, To: "worked"})
	on.want(on.read(deep.Path), "deep")

	d.move("work", "worked")
	r := d.review(draft)
	before, seq := d.everything(), d.seq()
	_, err := d.accept(r)
	d.code(err, api.CodeBadName)
	d.want(d.everything(), before)
	d.want(d.seq(), seq)

	d.move("worked", "work")
	r = d.review(draft)
	if _, err := d.accept(r); err != nil {
		d.Fatal(err)
	}
	d.want(d.read(deep.Path), "deep")
}

func updateIsNotWork(d *drafting) {
	d.write("a.txt", "a")
	draft, on := d.draft("x", "")
	mine := on.write("mine.txt", "m")
	theirs := d.write("theirs.txt", "t")
	r := d.review(draft)
	d.want(kinds(r), "put mine.txt")
	page, err := on.History(d.ctx, api.HistoryOptions{Limit: 1})
	d.want(err, nil)
	d.want(page.Changes[0].Entry.Path, "theirs.txt")
	d.want(page.Changes[0].Entry.Actor.User, "")
	refuse := func(undo int64, id string) {
		d.Helper()
		e, err := on.StatID(d.ctx, id)
		d.want(err, nil)
		_, err = on.Commit(d.ctx, api.CommitRequest{Key: api.NewKey(), Undoes: []int64{undo}, Ops: []api.Op{{Kind: api.OpDelete, ID: id, Base: e.Rev}}})
		d.code(err, api.CodeInvalid)
	}
	refuse(1, mine.ID)
	refuse(page.Changes[0].Seq, theirs.ID)
	_, err = on.Commit(d.ctx, api.CommitRequest{Key: api.NewKey(), Undoes: []int64{mine.Rev}, Ops: []api.Op{{Kind: api.OpDelete, ID: mine.ID, Base: mine.Rev}}})
	d.want(err, nil)
	d.want(len(d.review(draft).Changed), 0)
}

func dropAndReopen(d *drafting) {
	draft, on := d.draft("x", "")
	on.write("a.txt", "a")
	a := drafts(d.boss)
	d.want(a.DropDraft(d.ctx, draft.ID), nil)
	_, err := on.Stat(d.ctx, "a.txt")
	d.code(err, api.CodeNotFound)
	_, err = a.ReviewDraft(d.ctx, draft.ID)
	d.code(err, api.CodeNotFound)
	d.code(a.DropDraft(d.ctx, draft.ID), api.CodeNotFound)
	all, err := a.Drafts(d.ctx, d.id)
	d.want(err, nil)
	d.want(len(all), 1)
	d.want(all[0].Dropped != nil, true)

	second, _ := d.draft("x", "") // its name is free
	d.code(a.ReopenDraft(d.ctx, draft.ID), api.CodeExists)
	d.want(a.DropDraft(d.ctx, second.ID), nil)
	d.want(a.ReopenDraft(d.ctx, draft.ID), nil)
	d.want(on.read("a.txt"), "a")
	d.accepted(d.review(draft), 1, 0)
	d.want(d.read("a.txt"), "a")
	d.code(a.ReopenDraft(d.ctx, "dft_none"), api.CodeNotFound)
}

func draftOfAFolder(d *drafting) {
	in := d.write("docs/in.txt", "in")
	out := d.write("private/out.txt", "secret")
	draft, on := d.draft("x", "docs")
	d.want(draft.Folder, "docs")
	d.want(on.paths(api.ListOptions{Recursive: true}), []string{"docs", "docs/in.txt"})
	on.gone("private/out.txt")
	_, err := on.StatID(d.ctx, out.ID)
	d.code(err, api.CodeNotFound)
	_, err = on.ReadBlock(d.ctx, api.HashBlock([]byte("secret")), 0, -1)
	d.code(err, api.CodeNotFound)
	on.refused(api.CodeForbidden, put("elsewhere.txt", "x", 0))
	page, err := on.History(d.ctx, api.HistoryOptions{})
	d.want(err, nil)
	for _, c := range page.Changes {
		if strings.Contains(c.Entry.Path, "private") {
			d.Fatalf("%+v", c)
		}
	}

	on.write("docs/in.txt", "in the draft")
	d.write("private/out.txt", "secret 2")
	d.move("docs", "papers")
	r := d.review(draft)
	d.want(r.Folder, "papers")
	d.want(on.paths(api.ListOptions{Recursive: true}), []string{"papers", "papers/in.txt"})
	d.accepted(r, 1, 0)
	d.want(d.read("papers/in.txt"), "in the draft")
	d.want(d.stat("papers/in.txt").ID, in.ID)
}

func whatLeavesTheFolder(d *drafting) {
	d.write("pub/a.md", "one\n\ntwo\n\nthree\n")
	d.write("pub/moved.md", "m\n")
	d.write("pub/dead.md", "d\n")
	d.write("pub/sub/b.md", "b\n")
	d.write("pub/sub/deep/c.md", "c\n")
	d.write("pub/keep.md", "k\n")
	draft, on := d.draft("x", "pub")
	on.write("pub/a.md", "ONE\n\ntwo\n\nthree\n")
	on.move("pub/moved.md", "pub/sub/moved.md")
	on.remove("pub/dead.md")
	on.write("pub/sub/b.md", "b\nedited\n")
	on.write("pub/sub/new.md", "new\n")
	on.move("pub/keep.md", "pub/sub/keep.md")
	on.move("pub/sub", "pub/mine")

	d.move("pub/a.md", "secret/layoffs.md")
	d.write("secret/layoffs.md", "one\n\ntwo\n\nsecret\n")
	d.move("pub/moved.md", "secret/moved.md")
	d.move("pub/dead.md", "secret/dead.md")
	d.move("pub/sub", "secret/sub")
	d.write("secret/sub/passwords.md", "secret\n")
	d.write("secret/sub/b.md", "b\nsecret\n")
	outside := map[string]api.Entry{}
	for _, p := range d.paths(api.ListOptions{Folder: "secret", Recursive: true}) {
		outside[p] = d.stat(p)
	}

	r := d.review(draft)
	d.want(on.paths(api.ListOptions{Recursive: true}), []string{"pub", "pub/a.md", "pub/mine", "pub/mine/b.md", "pub/mine/keep.md", "pub/mine/new.md"})
	for p, want := range map[string]string{"pub/a.md": "ONE\n\ntwo\n\nthree\n", "pub/mine/b.md": "b\nedited\n", "pub/mine/new.md": "new\n"} {
		d.want(on.read(p), want)
	}
	page, err := on.History(d.ctx, api.HistoryOptions{})
	d.want(err, nil)
	for _, c := range page.Changes {
		if strings.Contains(c.Entry.Path+c.From, "secret") {
			d.Fatalf("%+v", c)
		}
	}
	d.want(kinds(r), "put pub/a.md, mkdir pub/mine, put pub/mine/b.md, move pub/mine/keep.md, put pub/mine/new.md")
	done := d.accepted(r, 5, 0)
	c, err := d.CommitAt(d.ctx, done.Seq)
	d.want(err, nil)
	d.want(c.Actor.Label, bob.Label)
	for p, was := range outside {
		d.want(d.stat(p), was)
	}
	d.want(d.read("pub/a.md"), "ONE\n\ntwo\n\nthree\n")
	d.want(len(d.review(draft).Changed), 0)

	d.move("secret/moved.md", "pub/moved.md") // what comes back is there again
	d.review(draft)
	d.want(on.read("pub/moved.md"), "m\n")
}

// whatAReviewShows is about someone who may see one folder of a drive.
func whatAReviewShows(d *drafting) {
	d.write("pub/out.md", "o")
	d.write("secret/in.md", "i")
	d.write("pub/both.md", "b\n")
	draft, on := d.draft("the plan", "")
	on.move("pub/out.md", "secret/layoffs.md")
	on.move("secret/in.md", "pub/in.md")
	on.move("secret", "hidden")
	on.write("pub/both.md", "mine\n")
	d.write("pub/both.md", "theirs\n")
	full := d.review(draft)

	part := d.in(d.T, bob, api.Editor, api.Grant{Drive: d.id, Folder: "pub", Write: true})
	_, err := drafts(part).ReviewDraft(d.ctx, draft.ID)
	d.code(err, api.CodeNotFound)

	d.accepted(full, 3, 1)
	see := d.open(d.T, d.ctx, part, d.id)
	page, err := see.History(d.ctx, api.HistoryOptions{Limit: 1})
	d.want(err, nil)
	d.want(page.Changes[0].Draft, "")
	c, err := see.CommitAt(d.ctx, page.Changes[0].Seq)
	d.want(err, nil)
	d.want(c.Accepted.By.User, ada.User)
	d.want(c.Accepted.Name+c.Accepted.Draft, "")

	// Dropping a draft takes access to all of what it covers.
	d.code(drafts(part).DropDraft(d.ctx, draft.ID), api.CodeNotFound)
	mixed := d.in(d.T, bob, api.Editor, api.Grant{Drive: draft.ID, Write: true}, api.Grant{Drive: d.id})
	d.code(drafts(mixed).DropDraft(d.ctx, draft.ID), api.CodeForbidden)
	own, err := drafts(part).CreateDraft(d.ctx, d.id, api.DraftRequest{Name: "own"})
	d.want(err, nil)
	all, err := drafts(part).Drafts(d.ctx, d.id)
	d.want(err, nil)
	d.want(len(all), 1)
	d.want(drafts(part).DropDraft(d.ctx, own.ID), nil)
}

func conflictsEnd(d *drafting) {
	for _, p := range []string{"back.txt", "theirs.txt", "same.bin", "F/moved.txt", "G/gone.txt"} {
		d.write(p, "\x00x=1\n")
	}
	draft, on := d.draft("x", "")
	d.write("same.bin", "\x00x=2\n")
	on.write("same.bin", "\x00x=2\n")
	for _, p := range []string{"back.txt", "theirs.txt", "F/moved.txt", "G/gone.txt"} {
		on.write(p, "\x00x=mine\n")
		d.write(p, "\x00x=theirs\n")
	}
	conflicts := func(r api.DraftReview) (all []string) {
		for _, c := range r.Changed {
			if c.Conflict != nil {
				all = append(all, c.Entry.Path)
			}
		}
		return all
	}
	r := d.review(draft)
	d.want(len(r.Changed), 4)
	d.want(conflicts(r), []string{"F/moved.txt", "G/gone.txt", "back.txt", "theirs.txt"})

	// The drive takes its change back, the draft takes the drive's, or the
	// folder of the copy goes.
	d.write("back.txt", "\x00x=1\n")
	on.write("theirs.txt", "\x00x=theirs\n")
	on.move("F/moved.txt", "moved.txt")
	on.remove("F")
	on.remove("G")
	r = d.review(draft)
	d.want(kinds(r), "delete F, delete G, put back.txt, put moved.txt")
	d.want(len(conflicts(r)), 0)
	d.write("theirs.txt", "\x00x=3\n")
	d.write("back.txt", "\x00x=3\n")
	d.write("F/moved.txt", "\x00x=3\n")
	d.write("G/gone.txt", "\x00x=3\n")
	r = d.review(draft)
	d.want(conflicts(r), []string{"back.txt", "moved.txt"})
	d.want(on.read("theirs.txt"), "\x00x=3\n")
	d.want(on.paths(api.ListOptions{Folder: "G"}), []string{"G/gone.txt"})
	for _, c := range r.Changed {
		if c.Conflict != nil {
			d.want(on.readRev(c.Conflict.ID, 0), "\x00x=3\n")
		}
	}
	d.want(len(on.paths(api.ListOptions{})), 7)
}

func deletesTheDriveKeeps(d *drafting) {
	d.write("old/a.txt", "a\n")
	d.write("b.txt", "b\n")
	d.write("c.txt", "c\n")
	draft, on := d.draft("x", "")
	on.remove("old")
	on.remove("b.txt")
	on.remove("c.txt")
	r := d.review(draft)
	d.write("old/new.txt", "written after the review\n")
	d.write("b.txt", "edited after the review\n")
	done := d.accepted(r, 1, 2)
	d.want(done.Left[0].Reason != "" && done.Left[1].Reason != "", true)
	d.want(d.paths(api.ListOptions{Recursive: true}), []string{"b.txt", "old", "old/a.txt", "old/new.txt"})

	// A long answer is the same when it is asked for again.
	for i := range 20 {
		d.write(fmt.Sprintf("many/%d.txt", i), "m\n")
	}
	d.review(draft)
	for i := range 20 {
		on.remove(fmt.Sprintf("many/%d.txt", i))
	}
	r = d.review(draft)
	for i := range 20 {
		d.write(fmt.Sprintf("many/%d.txt", i), "edited after the review\n")
	}
	req := api.AcceptRequest{Key: "long", Seq: r.Seq, Base: r.Base}
	done, err := drafts(d.boss).AcceptDraft(d.ctx, draft.ID, req)
	d.want(err, nil)
	d.want(len(done.Left), 20)
	again, err := drafts(d.boss).AcceptDraft(d.ctx, draft.ID, req)
	d.want(err, nil)
	d.want(len(again.Left), 20)
	d.want(again.Left[19].Entry, done.Left[19].Entry)
}

func deletesInWhatWasMovedOut(d *drafting) {
	d.write("old/keep/a.txt", "a")
	d.write("old/keep/b.txt", "b")
	d.write("old/c.txt", "c")
	draft, on := d.draft("x", "")
	on.move("old/keep", "keep")
	on.remove("old/c.txt")
	on.remove("old")
	on.remove("keep/a.txt")
	r := d.review(draft)
	d.want(kinds(r), "move keep, delete old, delete old/keep/a.txt")
	d.accepted(r, 3, 0)
	d.want(d.paths(api.ListOptions{Recursive: true}), []string{"keep", "keep/b.txt"})
	d.want(len(d.review(draft).Changed), 0)
}

func whatLeftAndIsGone(d *drafting) {
	d.write("pub/sub/a.md", "a\n")
	d.write("pub/sub/b.md", "b\n")
	d.write("pub/c.md", "c\n")
	draft, on := d.draft("x", "pub")
	on.move("pub/sub/a.md", "pub/a.md")
	on.move("pub/sub/b.md", "pub/b.md")
	on.write("pub/b.md", "b\nedited\n")
	d.move("pub/sub", "secret/sub")
	for _, p := range []string{"a", "b"} {
		d.move("secret/sub/"+p+".md", "secret/sub/layoffs "+p+".md")
		d.write("secret/sub/layoffs "+p+".md", p+"\nfire bob\n")
	}
	d.remove("secret/sub")
	d.move("pub/c.md", "secret/c.md")
	d.write("secret/c.md", "salaries\n")
	r := d.review(draft)
	d.want(on.paths(api.ListOptions{Recursive: true}), []string{"pub", "pub/b.md"})
	d.want(on.read("pub/b.md"), "b\nedited\n")
	d.want(kinds(r), "put pub/b.md")

	secret := d.stat("secret/c.md").CID
	d.write("secret/c.md", "nothing here\n")
	d.move("secret/c.md", "pub/c.md")
	d.review(draft)
	d.want(on.read("pub/c.md"), "nothing here\n")
	page, err := on.Changes(d.ctx, 0, 0)
	d.want(err, nil)
	for _, c := range page.Changes {
		if c.Entry.CID == secret || strings.Contains(c.Entry.Path+c.From, "secret") {
			d.Fatalf("%+v", c)
		}
	}
	d.accepted(d.review(draft), 1, 0)
}

func foldersMovedInADeletedOne(d *drafting) {
	d.write("D/M/old.txt", "o")
	d.write("D/sub/s.txt", "s")
	d.write("D/N/kept.txt", "k")
	d.write("E/e.txt", "e")
	draft, on := d.draft("x", "")
	on.move("D/M", "D/sub/M")
	on.write("D/sub/M/new.txt", "n")
	on.move("D/N", "N")
	on.move("E", "D/E")
	d.remove("D")
	r := d.review(draft)
	paths := []string{"D", "D/E", "D/E/e.txt", "D/sub", "D/sub/M", "D/sub/M/new.txt", "N", "N/kept.txt"}
	d.want(on.paths(api.ListOptions{Recursive: true}), paths)
	d.want(kinds(r), "mkdir D, move D/E, mkdir D/sub, mkdir D/sub/M, put D/sub/M/new.txt, restore N, restore N/kept.txt")
	d.accepted(r, 7, 0)
	d.want(d.paths(api.ListOptions{Recursive: true}), paths)
}

func backInAFolderThatComesBack(d *drafting) {
	file := d.write("a/dir/x.txt", "x\n")
	d.write("a/b/c.txt", "c\n")
	draft, on := d.draft("x", "a")
	on.move("a/dir/x.txt", "a/b/x.txt")
	d.remove("a/dir/x.txt")
	d.review(draft)
	d.want(on.paths(api.ListOptions{Recursive: true}), []string{"a", "a/b", "a/b/c.txt", "a/dir"})
	on.remove("a/b")
	trash, err := on.List(d.ctx, api.ListOptions{Deleted: true})
	d.want(err, nil)
	at := slices.IndexFunc(trash.Entries, func(e api.Entry) bool { return e.ID == file.ID })
	on.must(api.Op{Kind: api.OpRestore, ID: file.ID, Base: trash.Entries[at].Rev})
	d.want(on.read("a/b/x.txt"), "x\n")
	d.write("a/b/new.txt", "n\n")
	d.move("a/dir", "elsewhere") // out of which the file was deleted long before
	d.accepted(d.review(draft), 1, 0)
	d.want(on.paths(api.ListOptions{Recursive: true}), []string{"a", "a/b", "a/b/c.txt", "a/b/new.txt", "a/b/x.txt"})
	d.want(d.read("a/b/x.txt"), "x\n")
}

func folderThatBothBringBack(d *drafting) {
	d.write("a/one.txt", "1\n")
	draft, on := d.draft("x", "")
	d.write("a/two.txt", "2\n")
	folder := d.stat("a")
	d.remove("a")
	d.review(draft)
	for _, h := range []*harness{on, d.harness} {
		trash, err := h.List(d.ctx, api.ListOptions{Deleted: true})
		d.want(err, nil)
		at := slices.IndexFunc(trash.Entries, func(e api.Entry) bool { return e.ID == folder.ID })
		h.must(api.Op{Kind: api.OpRestore, ID: folder.ID, Base: trash.Entries[at].Rev})
	}
	d.want(len(d.review(draft).Changed), 0)
	d.want(on.everything(), d.everything())
}

func copiesWithANewName(d *drafting) {
	for _, p := range []string{"a.txt", "b.txt", "c.sh", "d.txt"} {
		d.write(p, "line\n")
	}
	draft, on := d.draft("x", "")
	exec := func(h *harness, p, text string, exec bool) {
		e := h.stat(p)
		op := put(p, text, e.Rev)
		op.Exec = exec
		h.must(op)
	}
	for _, p := range []string{"a.txt", "b.txt", "c.sh", "d.txt"} {
		on.write(p, "draft\n")
		exec(d.harness, p, "drive\n", p == "c.sh")
	}
	at := func(r api.DraftReview, p string) api.DraftChange {
		d.Helper()
		i := slices.IndexFunc(r.Changed, func(c api.DraftChange) bool { return c.Entry.Path == p })
		if i < 0 {
			d.Fatalf("%s is not in %s", p, kinds(r))
		}
		return r.Changed[i]
	}
	r := d.review(draft)
	// Taking the drive's version and keeping the copy as a file.
	on.move(at(r, "a.txt").Conflict.Path, "from the drive.txt")
	on.write("a.txt", "drive\n")
	// Putting the copy in the place of the file.
	copied := at(r, "b.txt").Conflict.Path
	on.remove("b.txt")
	on.move(copied, "b.txt")
	// The drive takes back what it changed with the content.
	exec(d.harness, "c.sh", "drive 2\n", false)
	d.remove("d.txt")

	r = d.review(draft)
	d.want(kinds(r), "delete b.txt, put b.txt, put c.sh, restore d.txt, put from the drive.txt")
	d.want(at(r, "b.txt").Conflict == nil, true)
	d.want(at(r, "d.txt").Conflict == nil, true)
	on.remove(at(r, "c.sh").Conflict.Path)
	d.accepted(d.review(draft), 5, 0)
	d.want(d.paths(api.ListOptions{}), []string{"a.txt", "b.txt", "c.sh", "d.txt", "from the drive.txt"})
	d.want(d.read("b.txt"), "drive\n")
	d.want(d.read("c.sh"), "draft\n")
	d.want(d.stat("c.sh").Exec, false)
}

// longUpdates has more changes than an update makes at once.
func longUpdates(d *drafting) {
	fill := func() {
		var ops []api.Op
		for range 400 {
			ops = append(ops, api.Op{Kind: api.OpMkdir, Path: "filler/" + api.NewKey()})
		}
		d.must(ops...)
	}
	lines := strings.Split("zero.\n\none.\n\ntwo.\n\nthree.\n\nfour.\n\nfive.\n\nsix.\n\nseven.\n\neight.\n", "\n\n")
	text := func(at int, s string) string {
		lines[at] = s
		return strings.Join(lines, "\n\n")
	}
	d.write("F/a.md", text(0, "zero."))
	d.write("G/a.txt", "g\n")
	draft, on := d.draft("x", "")
	folder, in := d.draft("y", "G")
	other := on.write("other.txt", "o")
	mine := slices.Clone(lines)
	mine[0] = "Draft zero."
	on.write("F/a.md", strings.Join(mine, "\n\n"))
	in.write("G/new.txt", "n")
	r, err := drafts(d.boss).ReviewDraft(d.ctx, draft.ID)
	d.want(err, nil)

	gone := d.stat("G")
	fill()
	d.write("F/a.md", text(8, "Drive eight.\n"))
	d.remove("G")
	fill()
	d.write("F/a.md", text(4, "Drive four."))
	fill()
	trash, err := d.List(d.ctx, api.ListOptions{Deleted: true})
	d.want(err, nil)
	at := slices.IndexFunc(trash.Entries, func(e api.Entry) bool { return e.ID == gone.ID })
	d.must(api.Op{Kind: api.OpRestore, ID: gone.ID, Base: trash.Entries[at].Rev})

	d.accepted(r, 1, 0, other.ID)
	mine[4], mine[8] = "Drive four.", "Drive eight.\n"
	d.want(on.read("F/a.md"), strings.Join(mine, "\n\n"))
	d.want(kinds(d.review(folder)), "put G/new.txt")
}

func placesNobodyLookedAt(d *drafting) {
	d.write("private/a.txt", "a")
	d.write("F/b.txt", "b\n")
	draft, on := d.draft("x", "")
	on.write("private/secret.txt", "s")
	r := d.review(draft)
	d.move("private", "public")
	_, err := d.accept(r)
	d.code(err, api.CodeStale)
	d.want(d.paths(api.ListOptions{Folder: "public"}), []string{"public/a.txt"})
	d.accepted(d.review(draft), 1, 0)

	// Nor does a file go into a folder that has another name on the drive.
	on.move("public", "private")
	one := on.write("private/one.txt", "1")
	old := on.write("private/a.txt", "A")
	r = d.review(draft)
	d.want(kinds(r), "move private, put private/a.txt, put private/one.txt")
	done := d.accepted(r, 1, 1, one.ID, old.ID)
	d.want(strings.Contains(done.Left[0].Reason, "public/one.txt"), true)
	d.want(d.read("public/a.txt"), "A")
	d.accepted(d.review(draft), 2, 0)
	d.want(d.read("private/one.txt"), "1")

	// What stays in the draft for that reason was not deleted with the folder it was in.
	d.write("inbox/report.txt", "r")
	tidy, there := d.draft("tidy", "")
	there.move("private", "archive")
	there.move("inbox/report.txt", "archive/report.txt")
	report, inbox := there.stat("archive/report.txt"), there.stat("inbox")
	there.remove("inbox")
	d.accepted(d.review(tidy), 0, 2, report.ID, inbox.ID)
	d.want(d.read("inbox/report.txt"), "r")

	folder, in := d.draft("y", "F")
	in.remove("F/b.txt")
	r = d.review(folder)
	d.write("F/b.txt", "b\nedited\n")
	d.move("F", "G")
	d.accepted(r, 0, 1)
}

func onlyThoseWhoWrote(d *drafting) {
	d.write("F/a.txt", "a\n")
	d.write("F/keep.txt", "k\n")
	d.write("F/sub/s.txt", "s\n")
	draft, on := d.draft("x", "F")
	write := func(session, p, text string, base int64) {
		d.Helper()
		_, err := on.Commit(d.ctx, api.CommitRequest{Key: api.NewKey(), Session: session, Ops: []api.Op{put(p, text, base)}})
		d.want(err, nil)
	}
	write("one", "F/a.txt", "a\nedited\n", on.stat("F/a.txt").Rev)
	d.move("F/a.txt", "other/a.txt")
	done := d.accepted(d.review(draft), 1, 0)
	c, err := d.CommitAt(d.ctx, done.Seq)
	d.want(err, nil)
	d.want(c.Actor.Session, "one")

	write("gone", "F/keep.txt", "k\nedited\n", on.stat("F/keep.txt").Rev)
	on.remove("F/sub")
	d.accepted(d.review(draft), 2, 0)
	write("gone", "F/sub/c.txt", "c\n", 0)
	d.accepted(d.review(draft), 2, 0)
	write("gone", "F/sub/c.txt", "c\nedited\n", on.stat("F/sub/c.txt").Rev)
	folder := on.stat("F/sub")
	on.remove("F/sub")
	d.accepted(d.review(draft), 1, 0)
	d.must(api.Op{Kind: api.OpRestore, ID: folder.ID, Base: d.seq()})
	d.review(draft)
	write("new", "F/sub/c.txt", "c\nagain\n", on.stat("F/sub/c.txt").Rev)
	done = d.accepted(d.review(draft), 1, 0)
	c, err = d.CommitAt(d.ctx, done.Seq)
	d.want(err, nil)
	d.want(c.Actor.Session, "new")

	// What came of nothing is no part of what comes later.
	write("two", "F/b.txt", "b\n", 0)
	on.remove("F/b.txt")
	d.accepted(d.review(draft), 0, 0)
	write("three", "F/b.txt", "again\n", 0)
	done = d.accepted(d.review(draft), 1, 0)
	c, err = d.CommitAt(d.ctx, done.Seq)
	d.want(err, nil)
	d.want(c.Actor.Session, "three")
}

func severalSessions(d *drafting) {
	draft, on := d.draft("x", "")
	for _, s := range []string{"one", "two"} {
		_, err := on.Commit(d.ctx, api.CommitRequest{Key: s, Session: s, Ops: []api.Op{put(s, s, 0)}})
		d.want(err, nil)
	}
	r := d.review(draft)
	req := api.AcceptRequest{Key: "k", Seq: r.Seq, Base: r.Base}
	done, err := drafts(d.boss).AcceptDraft(d.ctx, draft.ID, req)
	d.want(err, nil)
	c, err := d.CommitAt(d.ctx, done.Seq)
	d.want(err, nil)
	d.want(c.Actor.Label, bob.Label)
	d.want(c.Actor.Session, "")
	d.want(len(c.Accepted.Writers), 2)

	d.want(drafts(d.boss).DropDraft(d.ctx, draft.ID), nil)
	again, err := drafts(d.boss).AcceptDraft(d.ctx, draft.ID, req)
	d.want(err, nil)
	d.want(again, done)

	info, err := d.Info(d.ctx)
	d.want(err, nil)
	named, on := d.draft("named", "")
	on.write("n.txt", "n")
	r = d.review(named)
	byName := api.AcceptRequest{Key: "n", Seq: r.Seq, Base: r.Base}
	done, err = drafts(d.boss).AcceptDraft(d.ctx, info.Name+"/named", byName)
	d.want(err, nil)
	d.want(drafts(d.boss).DropDraft(d.ctx, named.ID), nil)
	again, err = drafts(d.boss).AcceptDraft(d.ctx, info.Name+"/named", byName)
	d.want(err, nil)
	d.want(again, done)
	req.Key = "other"
	_, err = drafts(d.boss).AcceptDraft(d.ctx, draft.ID, req)
	d.code(err, api.CodeNotFound)
}

func beforeAFolderWasShared(d *drafting) {
	first := d.write("secret/x/f.txt", "password")
	d.write("secret/x/f.txt", "clean")
	d.write("team/a.txt", "a")
	d.move("secret/x", "team/x")
	agent := d.in(d.T, bob, api.Editor, api.Grant{Drive: d.id, Folder: "team", Write: true})
	made, err := drafts(agent).CreateDraft(d.ctx, d.id, api.DraftRequest{Name: "x", Folder: "team/x"})
	d.want(err, nil)
	on := d.open(d.T, d.ctx, agent, made.ID)
	d.want(on.read("team/x/f.txt"), "clean")
	_, err = on.Manifest(d.ctx, first.ID, first.Rev)
	d.code(err, api.CodeNotFound)
	page, err := on.History(d.ctx, api.HistoryOptions{})
	d.want(err, nil)
	for _, c := range page.Changes {
		if c.Entry.CID == first.CID || strings.Contains(c.Entry.Path+c.From, "secret") {
			d.Fatalf("%+v", c)
		}
	}
	on.write("team/x/g.txt", "g")
	d.accepted(d.review(made), 1, 0)

	// A draft from before that still has what was cleaned out.
	d.write("secret/y/pay.txt", "password")
	old, _ := d.draft("old", "secret/y")
	d.remove("secret/y/pay.txt")
	d.move("secret/y", "team/y")
	_, err = agent.Open(d.ctx, old.ID)
	d.code(err, api.CodeNotFound)
	seen, err := drafts(agent).Drafts(d.ctx, d.id)
	d.want(err, nil)
	d.want(len(seen), 1)
	_, err = drafts(agent).UpdateDraft(d.ctx, old.ID)
	d.code(err, api.CodeNotFound)
	d.review(old)
	d.want(len(d.open(d.T, d.ctx, agent, old.ID).paths(api.ListOptions{Folder: "team/y"})), 0)

	d.write("hidden/deep/z/f.txt", "f")
	deep, _ := d.draft("deep", "hidden/deep/z")
	d.move("hidden/deep", "team/deep")
	_, err = agent.Open(d.ctx, deep.ID)
	d.code(err, api.CodeNotFound)
	d.review(deep)
	d.want(d.open(d.T, d.ctx, agent, deep.ID).read("team/deep/z/f.txt"), "f")
}

func whoMayDoWhat(d *drafting) {
	d.write("docs/a.txt", "a")
	d.write("other/b.txt", "b")
	draft, on := d.draft("x", "")
	on.write("docs/a.txt", "A")
	on.write("other/b.txt", "B")

	agent := d.in(d.T, bob, api.Editor, api.Grant{Drive: draft.ID, Write: true})
	in := drafts(agent)
	_, err := agent.Open(d.ctx, d.id)
	d.code(err, api.CodeNotFound)
	_, err = in.Drafts(d.ctx, d.id)
	d.code(err, api.CodeNotFound)
	_, err = in.CreateDraft(d.ctx, d.id, api.DraftRequest{Name: "mine"})
	d.code(err, api.CodeNotFound)
	_, err = in.CreateDraft(d.ctx, draft.ID, api.DraftRequest{Name: "mine"})
	d.code(err, api.CodeInvalid)
	d.code(in.DropDraft(d.ctx, draft.ID), api.CodeForbidden)
	r, err := in.UpdateDraft(d.ctx, draft.ID)
	d.want(err, nil)
	d.want(len(r.Changed), 2)
	_, err = in.AcceptDraft(d.ctx, draft.ID, api.AcceptRequest{Key: "k", Seq: r.Seq, Base: r.Base})
	d.code(err, api.CodeForbidden)
	open, err := agent.Drives(d.ctx)
	d.want(err, nil)
	d.want(len(open), 1)
	d.want(open[0].ID, draft.ID)
	_, err = agent.CreateToken(d.ctx, api.TokenRequest{Label: "wider", Kind: api.SandboxToken, Grants: []api.Grant{{Drive: d.id}}})
	d.want(err != nil, true)

	// An agent of the drive can make and drop drafts, and still not accept one.
	helper := d.in(d.T, api.Actor{User: ada.User, Name: ada.Name, Label: "helper", Kind: api.AgentToken}, api.Editor)
	own, err := drafts(helper).CreateDraft(d.ctx, d.id, api.DraftRequest{Name: "own"})
	d.want(err, nil)
	d.open(d.T, d.ctx, helper, own.ID).write("c.txt", "c")
	r = d.review(own)
	_, err = drafts(helper).AcceptDraft(d.ctx, own.ID, api.AcceptRequest{Key: "k", Seq: r.Seq, Base: r.Base})
	d.code(err, api.CodeForbidden)
	d.want(drafts(helper).DropDraft(d.ctx, own.ID), nil)
	d.code(drafts(helper).ReopenDraft(d.ctx, own.ID), api.CodeForbidden)

	// Access to one folder of the drive is not access to a draft of more, where
	// an update may bring things into the folder.
	part := d.in(d.T, bob, api.Editor, api.Grant{Drive: d.id, Folder: "docs", Write: true})
	_, err = drafts(part).ReviewDraft(d.ctx, draft.ID)
	d.code(err, api.CodeNotFound)
	all, err := drafts(part).Drafts(d.ctx, d.id)
	d.want(err, nil)
	d.want(len(all), 0)

	viewer := d.in(d.T, api.Actor{User: "usr_eve", Name: "Eve"}, api.Viewer)
	look := d.open(d.T, d.ctx, viewer, draft.ID)
	d.want(look.read("docs/a.txt"), "A")
	look.refused(api.CodeForbidden, put("c.txt", "c", 0))
	_, err = drafts(viewer).CreateDraft(d.ctx, d.id, api.DraftRequest{Name: "hers"})
	d.code(err, api.CodeForbidden)
	r, err = drafts(viewer).ReviewDraft(d.ctx, draft.ID)
	d.want(err, nil)
	_, err = drafts(viewer).AcceptDraft(d.ctx, draft.ID, api.AcceptRequest{Key: "k", Seq: r.Seq, Base: r.Base})
	d.code(err, api.CodeForbidden)
	d.code(drafts(viewer).DropDraft(d.ctx, draft.ID), api.CodeForbidden)

	// Who may do what is decided for the drive, not for each draft.
	_, err = d.boss.Members(d.ctx, draft.ID)
	d.want(err != nil, true)
	d.want(d.boss.RenameDrive(d.ctx, draft.ID, "z") != nil, true)
	d.want(d.boss.DeleteDrive(d.ctx, draft.ID) != nil, true)
	d.want(d.boss.SetMember(d.ctx, draft.ID, bob.User, api.Owner) != nil, true)
	_, err = d.boss.CreateInvite(d.ctx, draft.ID, api.Owner, 0)
	d.want(err != nil, true)

	stranger := d.in(d.T, api.Actor{User: "usr_mal", Name: "Mal"}, "")
	_, err = stranger.Open(d.ctx, draft.ID)
	d.code(err, api.CodeNotFound)
	_, err = drafts(stranger).ReviewDraft(d.ctx, draft.ID)
	d.code(err, api.CodeNotFound)
	d.want(d.read("docs/a.txt"), "a")
}

func draftNames(d *drafting) {
	a := drafts(d.boss)
	draft, on := d.draft("Spring cleaning", "")
	on.write("a.txt", "a")
	info, err := d.Info(d.ctx)
	d.want(err, nil)
	d.want(d.open(d.T, d.ctx, d.boss, info.Name+"/Spring cleaning").read("a.txt"), "a")
	r, err := a.ReviewDraft(d.ctx, info.Name+"/spring CLEANING")
	d.want(err, nil)
	d.want(r.ID, draft.ID)
	for name, code := range map[string]api.Code{"spring cleaning": api.CodeExists, "a/b": api.CodeInvalid, "": api.CodeInvalid, strings.Repeat("x", 500): api.CodeInvalid} {
		_, err := a.CreateDraft(d.ctx, d.id, api.DraftRequest{Name: name})
		d.code(err, code)
	}
	_, err = a.CreateDraft(d.ctx, d.id, api.DraftRequest{Name: "y", Folder: "nowhere"})
	d.code(err, api.CodeNotFound)
	_, err = a.CreateDraft(d.ctx, "nowhere", api.DraftRequest{Name: "y"})
	d.code(err, api.CodeNotFound)
	_, err = a.ReviewDraft(d.ctx, d.id)
	d.code(err, api.CodeInvalid)
	_, err = d.boss.Open(d.ctx, info.Name+"/nothing")
	d.code(err, api.CodeNotFound)
	drives, err := d.boss.Drives(d.ctx)
	d.want(err, nil)
	d.want(len(drives), 1)
}
