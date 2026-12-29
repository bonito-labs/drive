package history

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

type replayOp struct {
	kind        api.OpKind
	path, arg   string
	exec, byBob bool
}

// A flat map, independent of the drive's parent IDs, revisions and restore planner.
// Values are the part after the path in a listing: / for folders, * for executable
// files, then the quoted bytes for files.
type replayTree map[string]string

func (tree replayTree) listing() string {
	var b strings.Builder
	for _, p := range slices.Sorted(maps.Keys(tree)) {
		fmt.Fprintln(&b, p+tree[p])
	}
	return b.String()
}

func (tree replayTree) apply(op replayOp, trash map[string]replayTree) {
	parents := func(p string) {
		for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
			tree[dir] = "/"
		}
	}
	switch op.kind {
	case api.OpMkdir:
		parents(op.path)
		tree[op.path] = "/"
	case api.OpPut:
		parents(op.path)
		tree[op.path] = fmt.Sprintf(" %q", op.arg)
		if op.exec {
			tree[op.path] = "*" + tree[op.path]
		}
	case api.OpMove, api.OpDelete:
		taken := replayTree{}
		for p, v := range tree {
			if p == op.path || strings.HasPrefix(p, op.path+"/") {
				taken[p] = v
				delete(tree, p)
			}
		}
		if op.kind == api.OpDelete {
			trash[op.path] = taken
			return
		}
		parents(op.arg)
		for p, v := range taken {
			tree[op.arg+strings.TrimPrefix(p, op.path)] = v
		}
	case api.OpRestore:
		maps.Copy(tree, trash[op.path])
		delete(trash, op.path)
	}
}

func (op replayOp) commit(d *drive, deleted map[string]string) {
	d.Helper()
	if op.byBob {
		d = d.as(bob)
	}
	switch op.kind {
	case api.OpPut:
		old, _ := d.Stat(d.Context(), op.path)
		d.commit(api.Op{Kind: api.OpPut, Path: op.path, Base: old.Rev, Exec: op.exec,
			Content: &api.Content{Size: int64(len(op.arg)), Inline: []byte(op.arg)}})
	case api.OpMkdir:
		d.commit(api.Op{Kind: api.OpMkdir, Path: op.path})
	case api.OpMove:
		d.move(op.path, op.arg)
	case api.OpDelete:
		deleted[op.path] = d.entry(op.path).ID
		d.remove(op.path)
	case api.OpRestore:
		d.back(deleted[op.path])
	}
}

type replayVersion struct {
	id  string
	rev int64
}

// Read the revision from each page, even when the path has since been reused.
func checkReplayTree(d *drive, seq int64, want string) map[string]replayVersion {
	d.Helper()
	entries, err := all(d.Context(), d, api.ListOptions{Recursive: true, AsOf: seq, Limit: 2})
	if err != nil {
		d.Fatalf("list as of %d: %v", seq, err)
	}
	tree := replayTree{}
	versions := map[string]replayVersion{}
	for _, e := range entries {
		if _, seen := tree[e.Path]; seen || e.Deleted || e.ID == "" || e.Rev <= 0 || seq != 0 && e.Rev > seq {
			d.Fatalf("invalid or repeated entry as of %d: %+v", seq, e)
		}
		versions[e.Path] = replayVersion{e.ID, e.Rev}
		if e.Kind == api.Folder {
			tree[e.Path] = "/"
			continue
		}
		data, err := apitest.ReadAll(d.Context(), d, e.ID, e.Rev)
		if err != nil {
			d.Fatalf("read %s at %d: %v", e.Path, e.Rev, err)
		}
		tree[e.Path] = fmt.Sprintf(" %q", data)
		if e.Exec {
			tree[e.Path] = "*" + tree[e.Path]
		}
	}
	if got := tree.listing(); got != want {
		d.Fatalf("as of %d (0 is live), got\n%swant\n%s", seq, got, want)
	}
	return versions
}

type replayCase struct {
	name           string
	before, after  []replayOp
	restore        Moment
	snapshot, want string
	done, left     string
}

func (c replayCase) run(d *drive) {
	ctx := d.Context()
	model, trash := replayTree{}, map[string]replayTree{}
	deleted := map[string]string{}
	type checkpoint struct {
		seq      int64
		tree     string
		versions map[string]replayVersion
	}
	var history []checkpoint
	for _, op := range slices.Concat(c.before, c.after) {
		op.commit(d, deleted)
		model.apply(op, trash)
		seq, want := d.seq(), model.listing()
		if seq != int64(len(history)+1) {
			d.Fatalf("%+v: commit %d, want %d", op, seq, len(history)+1)
		}
		history = append(history, checkpoint{seq, want, checkReplayTree(d, 0, want)})
	}
	then, before := history[len(c.before)-1], history[len(history)-1]
	if then.tree != c.snapshot {
		d.Fatalf("model at %d:\n%sfixture:\n%s", then.seq, then.tree, c.snapshot)
	}

	m := c.restore
	m.AsOf = then.seq
	dry := Options{DryRun: true}
	if m.To == "" {
		dry.Review = new(string)
	}
	preview, err := Restore(ctx, d, m, dry)
	if err != nil || len(preview.Commits) != 0 || d.seq() != before.seq || !maps.Equal(before.versions, checkReplayTree(d, 0, before.tree)) {
		d.Fatalf("preview changed the drive or failed: %+v, %v", preview, err)
	}
	var apply Options
	if dry.Review != nil {
		apply.Review = &preview.Review
	}
	got, err := Restore(ctx, d, m, apply)
	if err != nil || !slices.Equal(got.Done, preview.Done) || !slices.Equal(got.Left, preview.Left) {
		d.Fatalf("preview %+v, restore %+v, %v", preview, got, err)
	}
	restored := checkReplayTree(d, 0, c.want)
	// The same path can have both a move and a deletion. Identify entries by
	// their final path (original path for deletions, destination for copies).
	paths := map[string]string{}
	for p, v := range before.versions {
		paths[v.id] = p
	}
	for p, v := range restored {
		paths[v.id] = p
	}
	var done []string
	for _, step := range got.Done {
		p := paths[step.ID]
		if m.To != "" {
			p = step.Path
		}
		done = append(done, string(step.Action)+" "+p)
	}
	slices.Sort(done)
	if strings.Join(done, ", ") != c.done || steps(got.Left) != c.left {
		d.Fatalf("done %v, left %v; want %q, %q", done, steps(got.Left), c.done, c.left)
	}
	seq := d.seq()
	if c.done == "" {
		if len(got.Commits) != 0 || seq != before.seq || !maps.Equal(before.versions, restored) {
			d.Fatalf("blocked restore changed the drive: %+v", got)
		}
	} else if seq != before.seq+1 || !slices.Equal(got.Commits, []int64{seq}) {
		d.Fatalf("expected one restore commit after %d, got %v", before.seq, got.Commits)
	} else if m.To != "" {
		for p, v := range before.versions {
			if restored[p] != v {
				d.Fatalf("copy changed %s from %+v to %+v", p, v, restored[p])
			}
		}
	} else {
		blocked := map[string]bool{}
		for _, step := range got.Left {
			blocked[step.ID] = true
		}
		for p, v := range then.versions {
			if m.Path != "" && p != m.Path && !strings.HasPrefix(p, m.Path+"/") {
				continue
			}
			// An unchanged descendant may have no step of its own.
			skipped := false
			for q := p; q != "."; q = path.Dir(q) {
				if blocked[then.versions[q].id] {
					skipped = true
					break
				}
			}
			if !skipped && restored[p].id != v.id {
				d.Fatalf("%s: restored %q, want original %q", p, restored[p].id, v.id)
			}
		}
	}
	again, err := Restore(ctx, d, m, Options{})
	if err != nil || len(again.Commits)+len(again.Done) != 0 || !slices.Equal(again.Left, got.Left) || d.seq() != seq {
		d.Fatalf("repeat: %+v, %v", again, err)
	}
	for _, past := range history {
		if versions := checkReplayTree(d, past.seq, past.tree); !maps.Equal(versions, past.versions) {
			d.Fatalf("versions at %d changed from %v to %v", past.seq, past.versions, versions)
		}
	}
}

func TestSnapshotReplay(t *testing.T) {
	put := func(p, body string) replayOp { return replayOp{kind: api.OpPut, path: p, arg: body} }
	bobPut := func(p, body string) replayOp { return replayOp{kind: api.OpPut, path: p, arg: body, byBob: true} }
	executable := func(p, body string) replayOp { return replayOp{kind: api.OpPut, path: p, arg: body, exec: true} }
	mkdir := func(p string) replayOp { return replayOp{kind: api.OpMkdir, path: p} }
	remove := func(p string) replayOp { return replayOp{kind: api.OpDelete, path: p} }
	move := func(p, to string) replayOp { return replayOp{kind: api.OpMove, path: p, arg: to} }
	undelete := func(p string) replayOp { return replayOp{kind: api.OpRestore, path: p} }
	cases := []replayCase{
		{
			name:   "whole drive restore skips a blocked branch",
			before: []replayOp{put("index", "old"), put("docs/plan", "first")},
			after: []replayOp{
				move("docs", "archive"), bobPut("archive/plan", "second"),
				bobPut("docs", "keep"), put("index", "new"),
			},
			restore:  Moment{},
			snapshot: "docs/\ndocs/plan \"first\"\nindex \"old\"\n",
			want:     "archive/\narchive/plan \"second\"\ndocs \"keep\"\nindex \"old\"\n",
			done:     "reverted index",
			left:     "left archive, left archive/plan",
		},
		{
			name:   "exact restore skips additions in a folder that cannot move back",
			before: []replayOp{put("project/index", "old"), put("archive/photos/cover", "cover")},
			after: []replayOp{
				move("archive/photos", "project/gallery"),
				bobPut("archive/photos/notes", "keep"),
				bobPut("project/gallery/new", "also keep"),
				put("project/index", "new"),
			},
			restore:  Moment{Path: "project", Exact: true},
			snapshot: "archive/\narchive/photos/\narchive/photos/cover \"cover\"\nproject/\nproject/index \"old\"\n",
			want: "archive/\narchive/photos/\narchive/photos/notes \"keep\"\n" +
				"project/\nproject/gallery/\nproject/gallery/cover \"cover\"\nproject/gallery/new \"also keep\"\nproject/index \"old\"\n",
			done: "reverted project/index",
			left: "left project/gallery, left project/gallery/new",
		},
		{
			name:   "a blocked branch preserves archived edits while a sibling restores",
			before: []replayOp{put("docs/guide/ch1/intro.md", "first"), put("docs/index.md", "approved")},
			after: []replayOp{
				move("docs/guide", "archive"),
				bobPut("archive/ch1/intro.md", "second"),
				bobPut("docs/guide/notes", "keep"),
				put("docs/index.md", "draft"),
			},
			restore:  Moment{Path: "docs"},
			snapshot: "docs/\ndocs/guide/\ndocs/guide/ch1/\ndocs/guide/ch1/intro.md \"first\"\ndocs/index.md \"approved\"\n",
			want: "archive/\narchive/ch1/\narchive/ch1/intro.md \"second\"\n" +
				"docs/\ndocs/guide/\ndocs/guide/notes \"keep\"\ndocs/index.md \"approved\"\n",
			left: "left archive, left archive/ch1/intro.md",
			done: "reverted docs/index.md",
		},
		{
			name:     "blocked folder restore leaves archived edits alone without exact",
			before:   []replayOp{put("docs/plan", "first")},
			after:    []replayOp{move("docs", "archive"), bobPut("archive/plan", "second"), put("docs", "replacement")},
			restore:  Moment{Path: "docs"},
			snapshot: "docs/\ndocs/plan \"first\"\n",
			want:     "archive/\narchive/plan \"second\"\ndocs \"replacement\"\n",
			left:     "left archive",
		},
		{
			name:     "blocked file restore leaves a replacement folder alone",
			before:   []replayOp{put("docs/plan", "first")},
			after:    []replayOp{remove("docs/plan"), bobPut("docs/plan/notes.md", "keep")},
			restore:  Moment{Path: "docs/plan", Exact: true},
			snapshot: "docs/\ndocs/plan \"first\"\n",
			want:     "docs/\ndocs/plan/\ndocs/plan/notes.md \"keep\"\n",
			left:     "left docs/plan",
		},
		{
			name:     "blocked folder restore leaves both folders alone",
			before:   []replayOp{put("docs/plan.md", "first")},
			after:    []replayOp{move("docs", "archive"), put("archive/plan.md", "second"), bobPut("docs/notes.md", "keep")},
			restore:  Moment{Path: "docs", Exact: true},
			snapshot: "docs/\ndocs/plan.md \"first\"\n",
			want:     "archive/\narchive/plan.md \"second\"\ndocs/\ndocs/notes.md \"keep\"\n",
			left:     "left archive",
		},
		{
			name:     "blocked child does not prevent restoring its sibling",
			before:   []replayOp{put("docs/plan", "first"), put("docs/index", "old")},
			after:    []replayOp{remove("docs/plan"), bobPut("docs/plan", "keep"), put("docs/index", "new")},
			restore:  Moment{Path: "docs"},
			snapshot: "docs/\ndocs/index \"old\"\ndocs/plan \"first\"\n",
			want:     "docs/\ndocs/index \"old\"\ndocs/plan \"keep\"\n",
			left:     "left docs/plan",
			done:     "reverted docs/index",
		},
		{
			name:     "a promoted subfolder can vacate the original folder name",
			before:   []replayOp{put("docs/current/plan", "first")},
			after:    []replayOp{move("docs", "archive"), move("archive/current", "docs")},
			restore:  Moment{Path: "docs", Exact: true},
			snapshot: "docs/\ndocs/current/\ndocs/current/plan \"first\"\n",
			want:     "docs/\ndocs/current/\ndocs/current/plan \"first\"\n",
			done:     "moved docs, moved docs/current",
		},
		{
			name: "restore between successive folder and file renames",
			before: []replayOp{
				put("draft/outline.md", "v1"),
				move("draft/outline.md", "draft/plan.md"),
				move("draft", "review"),
			},
			after: []replayOp{
				move("review", "approved"),
				move("approved/plan.md", "approved/final.md"),
				put("approved/final.md", "v2"),
				bobPut("approved/notes.md", "keep"),
				move("approved", "archive"),
			},
			restore:  Moment{Path: "review"},
			snapshot: "review/\nreview/plan.md \"v1\"\n",
			want:     "review/\nreview/notes.md \"keep\"\nreview/plan.md \"v1\"\n",
			done:     "moved review, reverted review/plan.md",
		},
		{
			name:   "exact folder restore reclaims a script name reused after archiving",
			before: []replayOp{executable("scripts/run.sh", "echo stable\n")},
			after: []replayOp{
				move("scripts/run.sh", "archive/run.sh"),
				bobPut("scripts/run.sh", "echo draft\n"),
				bobPut("archive/notes.md", "keep"),
			},
			restore:  Moment{Path: "scripts", Exact: true},
			snapshot: "scripts/\nscripts/run.sh* \"echo stable\\n\"\n",
			want:     "archive/\narchive/notes.md \"keep\"\nscripts/\nscripts/run.sh* \"echo stable\\n\"\n",
			done:     "deleted scripts/run.sh, moved scripts/run.sh",
		},
		{
			name:   "restore one file into a notes folder recreated by another editor",
			before: []replayOp{put("project/notes/plan.md", "approved"), put("project/notes/draft.md", "discard")},
			after: []replayOp{
				put("project/notes/plan.md", "revised"),
				remove("project/notes"),
				bobPut("project/notes/agenda.md", "next meeting"),
			},
			restore:  Moment{Path: "project/notes/plan.md"},
			snapshot: "project/\nproject/notes/\nproject/notes/draft.md \"discard\"\nproject/notes/plan.md \"approved\"\n",
			want:     "project/\nproject/notes/\nproject/notes/agenda.md \"next meeting\"\nproject/notes/plan.md \"approved\"\n",
			done:     "reverted project/notes/plan.md",
		},
		{
			name:   "copy an empty project template after its folders were filled and moved",
			before: []replayOp{mkdir("job/art/raw"), mkdir("job/art/final")},
			after: []replayOp{
				put("job/art/raw/notes.txt", "draft"),
				move("job/art/final", "job/delivery"),
				put("job/delivery/proof.txt", "approved"),
			},
			restore:  Moment{Path: "job", To: "template"},
			snapshot: "job/\njob/art/\njob/art/final/\njob/art/raw/\n",
			want: "job/\njob/art/\njob/art/raw/\njob/art/raw/notes.txt \"draft\"\n" +
				"job/delivery/\njob/delivery/proof.txt \"approved\"\n" +
				"template/\ntemplate/art/\ntemplate/art/final/\ntemplate/art/raw/\n",
			done: "restored template/art/final, restored template/art/raw",
		},
		{
			name:   "identical scripts keep their own modes after independent edits and a rename",
			before: []replayOp{executable("hooks/check", "echo ok\n"), put("hooks/check.sample", "echo ok\n")},
			after: []replayOp{
				move("hooks/check", "hooks/pre-commit"),
				executable("hooks/pre-commit", "echo live\n"),
				bobPut("hooks/check.sample", "echo draft\n"),
				put("hooks/check.backup", "echo ok\n"),
			},
			restore:  Moment{Path: "hooks"},
			snapshot: "hooks/\nhooks/check* \"echo ok\\n\"\nhooks/check.sample \"echo ok\\n\"\n",
			want:     "hooks/\nhooks/check* \"echo ok\\n\"\nhooks/check.backup \"echo ok\\n\"\nhooks/check.sample \"echo ok\\n\"\n",
			done:     "reverted hooks/check, reverted hooks/check.sample",
		},
		{
			name: "restore executable bits in both directions on identical bytes",
			before: []replayOp{
				executable("hooks/pre-commit", "#!/bin/sh\nexit 0\n"),
				put("hooks/pre-commit.sample", "#!/bin/sh\nexit 0\n"),
			},
			after: []replayOp{
				put("hooks/pre-commit", "#!/bin/sh\nexit 0\n"),
				executable("hooks/pre-commit.sample", "#!/bin/sh\nexit 0\n"),
			},
			restore:  Moment{Path: "hooks"},
			snapshot: "hooks/\nhooks/pre-commit* \"#!/bin/sh\\nexit 0\\n\"\nhooks/pre-commit.sample \"#!/bin/sh\\nexit 0\\n\"\n",
			want:     "hooks/\nhooks/pre-commit* \"#!/bin/sh\\nexit 0\\n\"\nhooks/pre-commit.sample \"#!/bin/sh\\nexit 0\\n\"\n",
			done:     "reverted hooks/pre-commit, reverted hooks/pre-commit.sample",
		},
		{
			name:     "copy the middle binary revision beside the latest one",
			before:   []replayOp{put("captures/probe.bin", "P\x00\xfeZ"), put("captures/probe.bin", "P\x00\xffZ")},
			after:    []replayOp{bobPut("captures/probe.bin", "P\x00\x80Z")},
			restore:  Moment{Path: "captures/probe.bin", To: "captures/recovered.bin"},
			snapshot: "captures/\ncaptures/probe.bin \"P\\x00\\xffZ\"\n",
			want:     "captures/\ncaptures/probe.bin \"P\\x00\\x80Z\"\ncaptures/recovered.bin \"P\\x00\\xffZ\"\n",
			done:     "restored captures/recovered.bin",
		},
		{
			name: "a destination file blocks nested leaves but a sibling still copies",
			before: []replayOp{
				put("docs/assets/icons/logo.svg", "<svg/>"),
				mkdir("docs/assets/uploads"),
				put("docs/index.md", "draft"),
			},
			after:    []replayOp{remove("docs"), bobPut("review/assets", "keep")},
			restore:  Moment{Path: "docs", To: "review"},
			snapshot: "docs/\ndocs/assets/\ndocs/assets/icons/\ndocs/assets/icons/logo.svg \"<svg/>\"\ndocs/assets/uploads/\ndocs/index.md \"draft\"\n",
			want:     "review/\nreview/assets \"keep\"\nreview/index.md \"draft\"\n",
			left:     "left review/assets/icons/logo.svg, left review/assets/uploads",
			done:     "restored review/index.md",
		},
		{
			name: "copy an earlier draft into existing release folders",
			before: []replayOp{
				put("draft/docs/guide.md", "v1"),
				put("draft/docs/index.md", "contents"),
				mkdir("draft/docs/images"),
			},
			after: []replayOp{
				put("draft/docs/guide.md", "v2"),
				remove("draft/docs/images"),
				put("release/docs/index.md", "contents"),
				bobPut("release/docs/notes.md", "keep"),
			},
			restore:  Moment{Path: "draft", To: "release"},
			snapshot: "draft/\ndraft/docs/\ndraft/docs/guide.md \"v1\"\ndraft/docs/images/\ndraft/docs/index.md \"contents\"\n",
			want: "draft/\ndraft/docs/\ndraft/docs/guide.md \"v2\"\ndraft/docs/index.md \"contents\"\n" +
				"release/\nrelease/docs/\nrelease/docs/guide.md \"v1\"\nrelease/docs/images/\nrelease/docs/index.md \"contents\"\nrelease/docs/notes.md \"keep\"\n",
			done: "restored release/docs/guide.md, restored release/docs/images",
		},
		{
			name: "exact restore returns moved folders and trims additions in both",
			before: []replayOp{
				put("project/draft/plan.md", "plan"),
				put("archive/photos/cover.jpg", "cover"),
				put("archive/photos/team.jpg", "team"),
			},
			after: []replayOp{
				move("project/draft", "archive/draft"),
				move("archive/photos", "project/gallery"),
				put("archive/draft/review.md", "late"),
				put("project/gallery/index.md", "new"),
				put("archive/log.md", "keep"),
			},
			restore: Moment{Path: "project", Exact: true},
			snapshot: "archive/\narchive/photos/\narchive/photos/cover.jpg \"cover\"\narchive/photos/team.jpg \"team\"\n" +
				"project/\nproject/draft/\nproject/draft/plan.md \"plan\"\n",
			want: "archive/\narchive/log.md \"keep\"\narchive/photos/\narchive/photos/cover.jpg \"cover\"\narchive/photos/team.jpg \"team\"\n" +
				"project/\nproject/draft/\nproject/draft/plan.md \"plan\"\n",
			done: "deleted archive/draft/review.md, deleted project/gallery/index.md, moved archive/photos, moved project/draft",
		},
		{
			name:   "restoring a moved guide keeps Bob's additions",
			before: []replayOp{put("docs/guide/intro.md", "approved")},
			after: []replayOp{
				move("docs/guide", "review"),
				put("review/intro.md", "draft"),
				bobPut("review/notes/bob.md", "fix title"),
				bobPut("docs/index.md", "contents"),
			},
			restore:  Moment{Path: "docs"},
			snapshot: "docs/\ndocs/guide/\ndocs/guide/intro.md \"approved\"\n",
			want: "docs/\ndocs/guide/\ndocs/guide/intro.md \"approved\"\n" +
				"docs/guide/notes/\ndocs/guide/notes/bob.md \"fix title\"\ndocs/index.md \"contents\"\n",
			done: "moved docs/guide, reverted docs/guide/intro.md",
		},
		{
			name: "a chapter cut before the book was deleted stays gone after restore",
			before: []replayOp{
				put("book/chapters/intro.md", "draft"),
				put("book/chapters/ending.md", "cut"),
				remove("book/chapters/ending.md"),
				remove("book"),
				undelete("book"),
			},
			after: []replayOp{
				put("book/chapters/intro.md", "revised"),
				put("book/chapters/notes.md", "temporary"),
				bobPut("book/index.md", "keep"),
			},
			restore:  Moment{Path: "book/chapters", Exact: true},
			snapshot: "book/\nbook/chapters/\nbook/chapters/intro.md \"draft\"\n",
			want:     "book/\nbook/chapters/\nbook/chapters/intro.md \"draft\"\nbook/index.md \"keep\"\n",
			done:     "deleted book/chapters/notes.md, reverted book/chapters/intro.md",
		},
	}
	for _, backend := range []struct {
		name string
		open func(*testing.T) *drive
	}{{"memory", newDrive}, {"store", realDrives(t)}} {
		t.Run(backend.name, func(t *testing.T) {
			for _, c := range cases {
				t.Run(c.name, func(t *testing.T) { c.run(backend.open(t)) })
			}
		})
	}
}
