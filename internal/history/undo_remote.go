package history

import (
	"context"
	"strings"
	"unicode/utf8"
)

// PlanVersion changes whenever the same drive and selection could give another
// plan, step text or review ID. A preview from a server with another version is
// not used, because applying it here would always look like a changed plan.
// Servers that send no version have version 0.
const PlanVersion = 0

// undoPlanner is a drive whose server can plan an undo next to its history.
type undoPlanner interface {
	// PlanUndo sends ask and decodes the plan into answer. It returns false if
	// the undo has to be planned here instead.
	PlanUndo(ctx context.Context, ask, answer any) (bool, error)
}

// planNear leaves a dry run to the server, which needs no request per file.
func (s Selection) planNear(ctx context.Context, d undoPlanner, o Options) (Result, bool, error) {
	// JSON would replace these bytes and ask about another session.
	if !utf8.ValidString(strings.Join([]string{s.Session, s.User, s.Label, s.Folder}, " ")) {
		return Result{}, false, nil
	}
	if s.Since != nil {
		// RFC 3339 cannot carry the seconds in the offset of an early local time.
		since := s.Since.UTC()
		s.Since = &since
	}
	ask := struct {
		Selection
		DryRun bool    `json:"dry_run"`
		Review *string `json:"review,omitempty"`
	}{s, true, o.Review}
	var plan struct {
		Result
		Version int `json:"plan_version"`
	}
	ok, err := d.PlanUndo(ctx, ask, &plan)
	if !ok || err != nil || plan.Version != PlanVersion || len(plan.Seqs) == 0 || (plan.Review != "") != (o.Review != nil) {
		return Result{}, false, err
	}
	return plan.Result, true, nil
}
