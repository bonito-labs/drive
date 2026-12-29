package apitest

import (
	"fmt"

	"github.com/bonito-labs/drive/internal/api"
)

func noRepositories(h *harness) {
	for _, p := range []string{".git", ".git/config", "a/.GIT/x", "a/.hg/hgrc", "a/.jj", ".svn", ".bzr", "git~1/x", "a/.git./x", "a/.g\u200cit", `a/x\.git`} {
		h.refused(api.CodeBadName, put(p, "x", 0))
		h.refused(api.CodeBadName, api.Op{Kind: api.OpMkdir, Path: p})
	}
	h.want(h.seq(), 0)
	e := h.write("repo/config", "x")
	folder, err := h.Stat(h.ctx, "repo")
	h.want(err, nil)
	h.refused(api.CodeBadName, api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "repo/.git"})
	h.refused(api.CodeBadName, api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: ".git/config"})
	h.refused(api.CodeBadName, api.Op{Kind: api.OpMove, ID: folder.ID, Base: folder.Rev, To: ".Git"})
	refusal := h.refused(api.CodeBadName, put("fine.txt", "x", 0), put(".git/x", "x", 0))
	h.want(refusal.Op, 1)
	h.gone("fine.txt")
	gone := h.must(api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})[0].Entry
	h.refused(api.CodeBadName, api.Op{Kind: api.OpRestore, ID: e.ID, Base: gone.Rev, To: "repo/.git/config"})
	// Files that only say how git treats others are ordinary.
	h.must(put(".gitattributes", "x", 0), put(".gitmodules", "x", 0), put("a/.gitignore", "x", 0), put(".github/ci.yml", "x", 0))
}

// ownNewFiles checks that only the maker of a new file, while nobody else has
// changed it, deletes it without a person.
func ownNewFiles(h *harness) {
	var old []api.Op
	for i := range 60 {
		old = append(old, put(fmt.Sprintf("old/%02d.txt", i), fmt.Sprint("kept ", i), 0))
	}
	h.must(old...)
	agents := 0
	agent := func() *harness {
		h.Helper()
		who := bob
		agents++
		who.Label = fmt.Sprint("agent ", agents)
		return h.as(Grant{Actor: who})
	}
	make30 := func(b *harness, folder string) api.Entry {
		h.Helper()
		var ops []api.Op
		for i := range 30 {
			ops = append(ops, put(fmt.Sprintf("%s/%02d.txt", folder, i), fmt.Sprint(folder, " new ", i), 0))
		}
		b.must(ops...)
		e, err := h.Stat(h.ctx, folder)
		h.want(err, nil)
		return e
	}
	drop := func(b *harness, folder string) error {
		h.Helper()
		e, err := h.Stat(h.ctx, folder)
		h.want(err, nil)
		_, err = b.commit(api.Op{Kind: api.OpDelete, ID: e.ID, Base: h.seq()})
		return err
	}
	entry := func(p string) api.Entry {
		h.Helper()
		e, err := h.Stat(h.ctx, p)
		h.want(err, nil)
		return e
	}
	waiting := func() int {
		h.Helper()
		list, err := h.Holds(h.ctx)
		h.want(err, nil)
		if len(list) == 0 {
			return 0
		}
		_, err = h.SettleHold(h.ctx, list[0].ID, false, "")
		h.want(err, nil)
		return list[0].Files
	}

	// Its own new files, also after it wrote them again.
	b := agent()
	make30(b, "tmp")
	b.must(put("tmp/00.txt", "again", entry("tmp/00.txt").Rev))
	h.want(drop(b, "tmp"), nil)
	h.want(waiting(), 0)

	// Another agent's.
	make30(b, "his")
	h.code(drop(agent(), "his"), api.CodeHeld)
	h.want(waiting(), 30)

	// A person changed some: those make it wait, and also after the maker writes them again.
	b = agent()
	make30(b, "seen")
	for i := range 25 {
		p := fmt.Sprintf("seen/%02d.txt", i)
		h.must(put(p, fmt.Sprint("by a person ", i), entry(p).Rev))
	}
	b.must(put("seen/00.txt", "over it", entry("seen/00.txt").Rev))
	h.code(drop(b, "seen"), api.CodeHeld)
	h.want(waiting(), 30) // with the 5 that would not have waited alone

	// Old files that it wrote over are not its own.
	b = agent()
	make30(h, "over")
	for i := range 30 {
		p := fmt.Sprintf("over/%02d.txt", i)
		b.must(put(p, fmt.Sprint("written over ", i), entry(p).Rev))
	}
	h.code(drop(b, "over"), api.CodeHeld)
	h.want(waiting(), 30)

	// Nor those that it moved into a folder of its own.
	b = agent()
	make30(h, "moved")
	for i := range 30 {
		p := fmt.Sprintf("moved/%02d.txt", i)
		b.must(api.Op{Kind: api.OpMove, ID: entry(p).ID, Base: entry(p).Rev, To: fmt.Sprintf("mine/%02d.txt", i)})
	}
	h.code(drop(b, "mine"), api.CodeHeld)
	h.want(waiting(), 30)

	// Nor copies of what was there.
	b = agent()
	var copies []api.Op
	for i := range 30 {
		copies = append(copies, put(fmt.Sprintf("copies/%02d.txt", i), fmt.Sprint("kept ", i), 0))
	}
	b.must(copies...)
	h.code(drop(b, "copies"), api.CodeHeld)
	h.want(waiting(), 30)

	// Nor what it brought back.
	make30(h, "back")
	whole := entry("back")
	gone := h.must(api.Op{Kind: api.OpDelete, ID: whole.ID, Base: h.seq()})[0].Entry
	b = agent()
	b.must(api.Op{Kind: api.OpRestore, ID: whole.ID, Base: gone.Rev})
	h.code(drop(b, "back"), api.CodeHeld)
	h.want(waiting(), 30)

	// With others in one commit, only the others count.
	b = agent()
	make30(b, "mixed")
	var ops []api.Op
	for _, p := range []string{"mixed", "old/00.txt", "old/01.txt", "old/02.txt", "old/03.txt", "old/04.txt", "old/05.txt"} {
		e := entry(p)
		base := e.Rev
		if e.Kind == api.Folder {
			base = h.seq()
		}
		ops = append(ops, api.Op{Kind: api.OpDelete, ID: e.ID, Base: base})
	}
	b.must(ops...)
	h.want(waiting(), 0)

	// What waits holds the others, not the journals.
	b = agent()
	_, err := b.commit(api.Op{Kind: api.OpDelete, ID: entry("old").ID, Base: h.seq()})
	h.code(err, api.CodeHeld)
	journal := b.write("db-journal", "journal")
	b.must(api.Op{Kind: api.OpDelete, ID: journal.ID, Base: journal.Rev})
	_, err = b.commit(api.Op{Kind: api.OpDelete, ID: entry("old/10.txt").ID, Base: entry("old/10.txt").Rev})
	h.code(err, api.CodeHeld)
	h.want(waiting(), 54)
}

// newFilesOthersMoved checks that new files count for their maker too once
// someone else brought back, moved or renamed a folder that they are in.
func newFilesOthersMoved(h *harness) {
	agents := 0
	agent := func() *harness {
		h.Helper()
		who := bob
		agents++
		who.Label = fmt.Sprint("agent ", agents)
		return h.as(Grant{Actor: who})
	}
	fill := func(b *harness, folder string) {
		h.Helper()
		var ops []api.Op
		for i := range 30 {
			ops = append(ops, put(fmt.Sprintf("%s/%02d.txt", folder, i), fmt.Sprint(folder, i), 0))
		}
		b.must(ops...)
	}
	entry := func(p string) api.Entry {
		h.Helper()
		e, err := h.Stat(h.ctx, p)
		h.want(err, nil)
		return e
	}
	drop := func(b *harness, folder string) error {
		h.Helper()
		_, err := b.commit(api.Op{Kind: api.OpDelete, ID: entry(folder).ID, Base: h.seq()})
		return err
	}

	b := agent()
	fill(b, "back/by/me")
	top := entry("back")
	gone := b.must(api.Op{Kind: api.OpDelete, ID: top.ID, Base: h.seq()})[0].Entry
	h.must(api.Op{Kind: api.OpRestore, ID: top.ID, Base: gone.Rev})
	h.code(drop(b, "back/by"), api.CodeHeld)

	// Also after the maker moved them out and wrote one again.
	b = agent()
	fill(b, "moved")
	top = entry("moved")
	h.must(api.Op{Kind: api.OpMove, ID: top.ID, Base: top.Rev, To: "kept"})
	b.must(api.Op{Kind: api.OpMove, ID: top.ID, Base: entry("kept").Rev, To: "out"}, put("out/00.txt", "again", entry("kept/00.txt").Rev))
	h.code(drop(b, "out"), api.CodeHeld)

	// Its own moves change nothing, nor do those of others beside it.
	b = agent()
	fill(b, "own/deep")
	beside := h.must(api.Op{Kind: api.OpMkdir, Path: "beside"})[0].Entry
	h.must(api.Op{Kind: api.OpMove, ID: beside.ID, Base: beside.Rev, To: "own/beside"})
	mine := entry("own/deep")
	b.must(api.Op{Kind: api.OpMove, ID: mine.ID, Base: mine.Rev, To: "mine"})
	h.want(drop(b, "mine"), nil)
}
