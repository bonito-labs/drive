package history

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"

	"github.com/bonito-labs/drive/internal/api"
)

// A review covers what the caller saw and the revisions it would change.
// A write elsewhere can advance the drive without changing the review.
type planReview struct {
	stale   error   // what a changed plan is refused with
	restore *Moment // nil for Undo
	scope   [3]string
	seqs    []int64
	steps   map[string]reviewedStep
}

type reviewedStep struct {
	Step
	rev     int64
	partial bool
}

func changedUndo() error {
	return api.Errorf(api.CodeStale, "This undo changed since the preview. Review it again before continuing. If the edits look the same, check the folder history for moves or replacements.")
}

// bind keeps subsequent batches on the drive that was reviewed.
func (r *planReview) bind(info api.DriveInfo) error {
	if r == nil {
		return nil
	}
	scope := [3]string{info.ID, info.Epoch, info.Prefix}
	if r.steps != nil && r.scope != scope {
		return r.stale
	}
	r.scope = scope
	return nil
}

func (r *planReview) check(g goal, p planned, o Options, narrowed bool) (string, error) {
	current := make(map[string]reviewedStep, len(p.done)+len(p.left))
	for _, step := range p.left {
		current[step.ID] = reviewedStep{Step: step}
	}
	for _, t := range g.targets {
		if step, ok := p.done[t.id]; ok {
			current[t.id] = reviewedStep{Step: step, rev: t.rev}
		}
	}
	for id, rev := range p.along {
		current[id] = reviewedStep{Step: p.done[id], rev: rev}
	}
	for _, owner := range p.owners {
		if _, ok := p.done[owner]; !ok {
			return "", r.stale
		}
	}
	if narrowed {
		// Once a batch commits or an op is refused, the plan can shrink.
		// No other entry or revision may take its place.
		if !slices.Equal(g.undoes, r.seqs) {
			return "", r.stale
		}
		for id, next := range current {
			if next.Action == Left {
				continue
			}
			old, ok := r.steps[id]
			if !ok || old.Action == Left || old.rev != next.rev || old.Path != next.Path {
				return "", r.stale
			}
			// A move can be all that is left of a move and edit in two batches.
			if old.Step != next.Step && !(old.partial && next.Action == Moved) {
				return "", r.stale
			}
		}
		return "", nil
	}
	sum := sha256.New()
	fmt.Fprintf(sum, "%q %v\n", r.scope, g.undoes)
	// Two earlier versions of a file can give identical steps.
	if m := r.restore; m != nil {
		fmt.Fprintf(sum, "restore %q %d %t\n", m.Path, m.AsOf, m.Exact)
	}
	for _, id := range slices.Sorted(maps.Keys(current)) {
		s := current[id]
		if s.SharedCreate {
			fmt.Fprintln(sum, "shared creation")
		}
		fmt.Fprintf(sum, "%q %q %q %q %d\n", id, s.Path, s.Action, s.Text, s.rev)
	}
	mark := fmt.Sprintf("%x", sum.Sum(nil))
	if o.DryRun {
		return mark, nil
	}
	if mark != *o.Review {
		return "", r.stale
	}
	r.seqs, r.steps = g.undoes, current
	return "", nil
}

// A folder delete takes its children with it. Send only the shared files
// that this batch removes, and only after checking the whole review.
func (p planned) sharedUndo(r *planReview, count int) (map[string]int64, error) {
	var shared map[string]int64
	var deleting map[string]bool
	for id, step := range p.done {
		if !step.SharedCreate {
			continue
		}
		if r == nil {
			return nil, api.Errorf(api.CodeStale, "Another save also requested this file. Preview and confirm this undo before continuing.")
		}
		if deleting == nil {
			deleting = make(map[string]bool, count)
			for i, op := range p.ops[:count] {
				if op.Kind == api.OpDelete {
					deleting[p.owners[i]] = true
				}
			}
			shared = map[string]int64{}
		}
		if deleting[cmp.Or(p.deletedWith[id], id)] {
			shared[id] = r.steps[id].rev
		}
	}
	return shared, nil
}

// A reviewed plan uses dry-run ops until the check succeeds. Only then
// upload the merged files in the batch that is about to be committed.
func (g goal) uploadMerges(ctx context.Context, d api.Drive, ops []api.Op) error {
	pending := map[string]int{}
	for i, op := range ops {
		if op.Kind == api.OpPut && op.Content == nil {
			pending[op.ID] = i
		}
	}
	if len(pending) == 0 {
		return nil
	}
	for _, t := range g.targets {
		if i, ok := pending[t.id]; ok {
			body, err := api.Upload(ctx, d, bytes.NewReader(t.want.content.data))
			if err != nil {
				return err
			}
			ops[i].Content = body
		}
	}
	return nil
}
