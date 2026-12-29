package cli

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// Two different folders go to the trash at the same path. Only the last
// folder made there survives. The list of files covers both deletes.
func TestApproveReusedFolderPath(t *testing.T) {
	for _, tc := range []struct {
		reason api.HoldReason
		byID   bool
	}{
		{api.HeldDeletes, false},
		{api.HeldDeletes, true},
		{api.HeldByRule, true},
	} {
		reason := tc.reason
		t.Run(string(reason)+"/id="+strconv.FormatBool(tc.byID), func(t *testing.T) {
			r := newPreviewRig(t)
			r.ops(previewPut("team/a", "a"), previewPut("team/b", "b"), previewPut("team/c", "c"), previewPut("team/d", "d"), previewPut("team/e", "e"))
			if reason == api.HeldByRule {
				r.askFirst()
			}
			at := func(p string) api.Entry {
				t.Helper()
				e, err := r.seed.Stat(t.Context(), p)
				if err != nil {
					t.Fatal(err)
				}
				return e
			}
			keep, first, second := at("team/cur/x.txt"), at("team"), at("spare")
			seq := at("team/e").Rev
			remove := api.Op{Kind: api.OpDelete, Path: "team", Base: seq}
			if tc.byID {
				remove.ID, remove.Path = first.ID, ""
			}
			_, err := r.robot("").Commit(t.Context(), api.CommitRequest{Key: "replace", Ops: []api.Op{
				{Kind: api.OpMove, ID: keep.ID, Base: keep.Rev, To: "saved"},
				remove,
				{Kind: api.OpMove, ID: second.ID, Base: second.Rev, To: "team"},
				{Kind: api.OpDelete, ID: second.ID, Base: seq},
				{Kind: api.OpMkdir, Path: "team"},
			}})
			if api.CodeOf(err) != api.CodeHeld {
				t.Fatal(err)
			}
			holds, err := r.seed.Holds(t.Context())
			if err != nil || len(holds) != 1 || holds[0].Reason != reason {
				t.Fatal(holds, err)
			}
			watch := &previewStats{Drive: r.seed}
			r.seed = watch
			d, out := r.show(holds[0].ID)
			if !slices.Equal(d.DeletedFolders, []string{"team"}) || d.Would.Files != 6 || !strings.Contains(out, "6 files") || strings.Contains(out, "Delete the folder team with 6 files") {
				t.Errorf("wrong deletion counts:\n%s", out)
			}
			if reason == api.HeldDeletes && (watch.ids[first.ID] != 0 || watch.ids[second.ID] != 1) {
				t.Fatalf("extra delete lookups: %v", watch.ids)
			}
			if got := deleteTargets(d); got != "6 files and one or more folders" {
				t.Errorf("confirmation targets: %s", got)
			}
			firstStep := "Delete the folder team"
			if reason == api.HeldDeletes && tc.byID {
				// The trial does not identify the first root by ID.
				firstStep = "Delete an item from the list."
			}
			rest := out
			for _, line := range []string{"Move team/cur/x.txt to saved", firstStep, "Move spare to team", "Delete the folder team", "Make the folder team"} {
				var ok bool
				if _, rest, ok = strings.Cut(rest, line); !ok {
					t.Errorf("missing %q in order:\n%s", line, out)
					break
				}
			}
			if got, err := r.seed.SettleHold(t.Context(), holds[0].ID, true, d.Mark); err != nil || got != *d.Would {
				t.Fatal(got, err)
			}
			if id := at("team").ID; id == first.ID || id == second.ID || at("saved").ID != keep.ID {
				t.Fatal("wrong folder or file survived")
			}
		})
	}
}

// A second commit moves a folder whose parent was renamed in the first.
func TestApproveReusedFolderSummary(t *testing.T) {
	r := newPreviewRig(t)
	seed := []api.Op{previewPut("project/pack/keep", "ok"), previewPut("later", "extra")}
	for i := range 6 {
		seed = append(seed, previewPut("project/pack/old/"+strconv.Itoa(i), "x"))
	}
	r.ops(seed...)
	pack, err := r.seed.Stat(t.Context(), "project/pack")
	if err != nil {
		t.Fatal(err)
	}
	bot := r.robot("")
	for _, ops := range [][]api.Op{
		{{Kind: api.OpMove, Path: "project", To: "stage", Base: pack.Rev}, {Kind: api.OpDelete, Path: "stage/pack/old", Base: pack.Rev}},
		{{Kind: api.OpMove, ID: pack.ID, To: "archive", Base: pack.Rev}, {Kind: api.OpDelete, Path: "later", Base: pack.Rev}},
	} {
		if _, err := bot.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: ops}); api.CodeOf(err) != api.CodeHeld {
			t.Fatal(err)
		}
	}
	holds, err := r.seed.Holds(t.Context())
	if err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}
	shown, out := r.show(holds[0].ID)
	if shown.Would.Applied != 2 || !strings.Contains(out, "Deletions can happen between these changes.") ||
		!strings.Contains(out, "Move stage/pack to archive") || !strings.Contains(out, "  possibly archive/old/0") {
		t.Error(out)
	}
}

// Rotating the parent can also put a second folder at a deleted path.
func TestApproveReusedChildFolder(t *testing.T) {
	r := newPreviewRig(t)
	r.ops(previewPut("spare/cur/x.txt", "new"))
	shown := api.HeldDetail{
		Hold:           api.Hold{Reason: api.HeldDeletes},
		DeletedFolders: []string{"team/cur"},
		Commits: []api.HeldCommit{{Ops: []api.Op{
			{Kind: api.OpDelete, Path: "team/cur"},
			{Kind: api.OpMove, Path: "team", To: "archive"},
			{Kind: api.OpMove, Path: "spare", To: "team"},
			{Kind: api.OpDelete, Path: "team/cur"},
		}}},
	}
	shown.Shows("mark", api.HoldResult{Applied: 1, Files: 2}, []string{"team/cur/x.txt", "team/cur/x.txt"})
	if got := deleteTargets(shown); got != "2 files and one or more folders" {
		t.Errorf("confirmation targets: %s", got)
	}
	var out strings.Builder
	if err := showHeld(t.Context(), &out, r.seed, shown, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Deletions can happen between these changes.") ||
		strings.Contains(out.String(), "  with archive/cur/x.txt") || !strings.Contains(out.String(), "possible destinations") {
		t.Error(out.String())
	}
	shown.Commits[0].Outcomes = []api.Outcome{api.Applied, api.Applied, api.Applied, api.Applied}
	shown.DeletedFoldersTruncated = true
	out.Reset()
	if err := showHold(t.Context(), &out, r.seed, shown, "Drive", "bonito"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "More folders will be deleted") || strings.Contains(out.String(), "Changes in order:") {
		t.Error(out.String())
	}
	shown.Commits[0].Ops[2].To = "tea"
	shown.Commits = append(shown.Commits, api.HeldCommit{Stale: true, Ops: []api.Op{{Kind: api.OpMove, To: "team"}}})
	if movesToDeletedFolder(shown) {
		t.Error("a partial name or a stale move cannot replace the folder")
	}
}

// Every move still reads its original folder. A bulk delete adds no lookups.
type previewStats struct {
	api.Drive
	paths []string
	ids   map[string]int
}

func (d *previewStats) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	if d.ids == nil {
		d.ids = make(map[string]int)
	}
	d.ids[id]++
	return d.Drive.Manifest(ctx, id, rev)
}

func (d *previewStats) Stat(ctx context.Context, path string) (api.Entry, error) {
	d.paths = append(d.paths, path)
	return d.Drive.Stat(ctx, path)
}

func TestApproveIntermediateDelete(t *testing.T) {
	r := newPreviewRig(t)
	r.ops(previewPut("reports/cur/x.txt", "x"), previewPut("reports/keep", "kept"), previewPut("reports/cur/AGENTS.md", "instructions"),
		previewPut("reports/cur/a", "a"), previewPut("reports/cur/b", "b"),
		previewPut("reports/cur/c", "c"), previewPut("reports/cur/d", "d"))
	keep, err := r.seed.Stat(t.Context(), "reports/keep")
	if err != nil {
		t.Fatal(err)
	}
	base := keep.Rev
	ops := []api.Op{
		{Kind: api.OpMove, Path: "reports", To: "stage", Base: base},
		{Kind: api.OpDelete, Path: "stage/cur", Base: base},
		{Kind: api.OpMove, Path: "stage", To: "pending", Base: base},
		{Kind: api.OpMove, Path: "pending", To: "archive", Base: base},
	}
	_, err = r.robot("").Commit(t.Context(), api.CommitRequest{Key: "archive", Ops: ops})
	if api.CodeOf(err) != api.CodeHeld {
		t.Fatal(err)
	}
	holds, err := r.seed.Holds(t.Context())
	if err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}
	d, out := r.show(holds[0].ID)
	if !slices.Equal(d.DeletedFolders, []string{"stage/cur"}) || d.Would.Files != 6 {
		t.Fatalf("trial: %v, %+v", d.DeletedFolders, d.Would)
	}
	for _, phrase := range []string{"  with stage/cur/x.txt", "  possibly pending/cur/x.txt", "  possibly archive/cur/x.txt",
		"If moved here, agents or programs would follow archive/cur/AGENTS.md", "+instructions"} {
		if !strings.Contains(out, phrase) || strings.Contains(out, "  with archive/cur/x.txt") {
			t.Fatalf("missing %q or wrong projection after intermediate delete:\n%s", phrase, out)
		}
	}
	for _, n := range []int{50, 51} {
		shown := d
		shown.Commits = slices.Clone(d.Commits)
		c := &shown.Commits[0]
		c.Ops, c.Outcomes = slices.Clone(c.Ops), slices.Clone(c.Outcomes)
		for len(c.Ops) < n {
			c.Ops = append(c.Ops, api.Op{Kind: api.OpMkdir, Path: "folder-" + strconv.Itoa(len(c.Ops))})
			c.Outcomes = append(c.Outcomes, api.Applied)
		}
		watch := &previewStats{Drive: r.seed}
		var b strings.Builder
		if err := showHeld(t.Context(), &b, watch, shown, true); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(b.String(), "Changes in order:") != (n == 50) ||
			strings.Contains(b.String(), "Deletions can happen between") != (n == 51) ||
			!strings.Contains(b.String(), "possibly archive/cur/x.txt") ||
			slices.Contains(watch.paths, "reports/cur") || slices.Contains(watch.paths, "stage/cur") {
			t.Errorf("%d operations, lookups %v:\n%s", n, watch.paths, b.String())
		}
	}
	if got, err := r.seed.SettleHold(t.Context(), holds[0].ID, true, d.Mark); err != nil || got != *d.Would {
		t.Fatal(got, err)
	}
	if e, err := r.seed.Stat(t.Context(), "archive/keep"); err != nil || e.ID != keep.ID {
		t.Fatal(e, err)
	}
	if _, err := r.seed.Stat(t.Context(), "archive/cur"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal(err)
	}
}
