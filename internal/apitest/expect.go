package apitest

import (
	"github.com/bonito-labs/drive/internal/api"
)

func expects(e api.Entry) api.Op {
	return api.Op{Kind: api.OpExpect, ID: e.ID, Path: e.Path}
}

func expectedFolder(h *harness) {
	h.write("a/b/one", "1")
	b := h.stat("a/b")

	before := h.seq()
	h.want(h.must(expects(b))[0].Outcome, api.Unchanged)
	h.want(h.seq(), before)
	h.want(h.stat("a/b").Rev, b.Rev)

	// What goes into the folder does not change the folder, and leaves one change each.
	for _, p := range []string{"a/b/two", "a/b/sub/three"} {
		results := h.must(expects(b), put(p, "x", 0))
		h.want([]any{results[0].Outcome, results[1].Outcome}, []any{api.Unchanged, api.Applied})
	}
	page, err := h.Changes(h.ctx, before, 100)
	h.want(err, nil)
	var changed []string
	for _, c := range page.Changes {
		changed = append(changed, string(c.Kind)+" "+c.Entry.Path)
	}
	h.want(changed, []string{"put a/b/two", "mkdir a/b/sub", "put a/b/sub/three"})

	for _, op := range []api.Op{
		{Kind: api.OpExpect, Path: "a/b"},
		{Kind: api.OpExpect, ID: b.ID},
		{Kind: api.OpExpect, ID: b.ID, Path: "a/b", Base: b.Rev},
		{Kind: api.OpExpect, ID: b.ID, Path: "a/b", Content: text("x")},
		expects(h.stat("a/b/one")),
	} {
		h.refused(api.CodeInvalid, op)
	}

	// The refusal names the op, and nothing beside it is applied.
	refuse := func(code api.Code, e api.Entry) {
		h.Helper()
		seq := h.seq()
		refusal := h.refused(code, put("beside", "x", 0), expects(e), put(e.Path+"/late", "x", 0))
		h.want(refusal.Op, 1)
		h.want(h.seq(), seq)
		h.gone("beside")
	}

	// A folder above is renamed: the path is another, though the rev is not.
	h.move("a", "z")
	h.want(h.stat("z/b").Rev, b.Rev)
	refuse(api.CodeStale, b)
	h.gone("a")
	h.move("z", "a")
	h.must(expects(b))

	// a/b becomes a, and something else becomes a/b.
	h.move("a", "old")
	h.move("old/b", "a")
	refuse(api.CodeStale, b)
	h.gone("a/b")
	h.must(api.Op{Kind: api.OpMkdir, Path: "a/b"})
	refuse(api.CodeStale, b)
	h.gone("a/b/late")

	// Moved away and back, it is the same folder at the same place.
	a := h.stat("a")
	h.move("a", "away")
	refuse(api.CodeStale, a)
	h.move("away", "a")
	h.must(expects(a))

	// A retry gets the first answer, wherever the folder is by then.
	req := api.CommitRequest{Key: "expects once", Ops: []api.Op{expects(a), put("a/kept", "x", 0)}}
	first, err := h.Commit(h.ctx, req)
	h.want(err, nil)
	h.remove("a")
	again, err := h.Commit(h.ctx, req)
	h.want(err, nil)
	h.want([]any{again.Seq, again.Results[1].Entry.ID}, []any{first.Seq, first.Results[1].Entry.ID})
	h.gone("a")

	refuse(api.CodeStale, a)
	h.gone("a")
	h.must(api.Op{Kind: api.OpMkdir, Path: "a"})
	refuse(api.CodeStale, a)
	h.gone("a/late")
}

func expectedInScope(h *harness, grant FolderGrant) {
	h.write("a/b/one", "1")
	h.write("other/two", "2")
	b, other := h.stat("a/b"), h.stat("other")
	s := h.as(Grant{Actor: bob, Prefix: "a/b"})
	s.must(expects(b), put("a/b/scoped", "x", 0))

	// A folder outside answers like one that never was, also when its path is right.
	never := other
	never.ID = "ent_404404"
	h.want(s.refused(api.CodeNotFound, expects(other)), s.refused(api.CodeNotFound, expects(never)))

	// Every implementation can see a rename within the granted folder.
	h.write("a/b/child/one", "1")
	child := h.stat("a/b/child")
	h.move("a/b/child", "a/b/moved")
	refusal := s.refused(api.CodeStale, expects(child), put("a/b/child/late", "x", 0))
	h.want([]any{refusal.Current.ID, refusal.Current.Path}, []any{child.ID, "a/b/moved"})
	h.gone("a/b/child")

	h.move("a", "z")
	switch grant {
	case GrantByPath:
		// Mem grants a fixed path. The folder has moved outside it.
		s.refused(api.CodeNotFound, expects(b), put("a/b/late", "x", 0))
	case GrantByID:
		refusal := s.refused(api.CodeStale, expects(b), put("a/b/late", "x", 0))
		h.want([]any{refusal.Current.ID, refusal.Current.Path}, []any{b.ID, "z/b"})
	default:
		h.Fatalf("unknown folder grant %d", grant)
	}
	h.gone("a")
}

func expectedWhenApproved(h *harness) {
	b := h.as(Grant{Actor: bob})
	for _, c := range []struct {
		name   string
		change func(p string)
		want   api.HoldResult
	}{
		{"same", func(string) {}, api.HoldResult{Applied: 1}},
		{"moved back", func(p string) { h.move(p, p+" away"); h.move(p+" away", p) }, api.HoldResult{Applied: 1}},
		{"renamed", func(p string) { h.move(p, p+" away") }, api.HoldResult{Stale: 1}},
		{"trashed", func(p string) { h.remove(p) }, api.HoldResult{Stale: 1}},
		{"replaced", func(p string) { h.remove(p); h.must(api.Op{Kind: api.OpMkdir, Path: p}) }, api.HoldResult{Stale: 1}},
	} {
		h.must(api.Op{Kind: api.OpMkdir, Path: c.name})
		h.rule(api.Rule{ID: "ask-first", Where: []string{c.name + "/"}})
		b.refused(api.CodeHeld, expects(h.stat(c.name)), put(c.name+"/new", "x", 0))
		list, err := h.Holds(h.ctx)
		h.want(err, nil)
		h.want(len(list), 1)
		h.want(list[0].Files, 1)
		shown, err := h.Held(h.ctx, list[0].ID)
		h.want(err, nil)
		h.want([]any{len(shown.Commits), len(shown.Commits[0].Ops), shown.Commits[0].Ops[0].Kind}, []any{1, 1, api.OpPut})
		c.change(c.name)
		done, err := Settle(h.ctx, h, list[0].ID, true)
		h.want(err, nil)
		h.want(done, c.want)
		if c.want.Applied == 1 {
			h.want(h.read(c.name+"/new"), "x")
		} else {
			h.gone(c.name + "/new")
		}
	}
}
