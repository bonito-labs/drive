package history

import (
	"context"

	"github.com/bonito-labs/drive/internal/api"
)

// DiffDraft says what a draft would do to every file, in the order of the
// review. drive is what it is a draft of, or nil if the caller only has the draft.
func DiffDraft(ctx context.Context, drive, draft api.Drive, changed []api.DraftChange) ([]FileDiff, error) {
	all := make([]FileDiff, len(changed))
	err := each(ctx, len(changed), func(ctx context.Context, i int) (err error) {
		all[i], err = diffDraft(ctx, drive, draft, changed[i])
		return err
	})
	return all, err
}

func diffDraft(ctx context.Context, drive, draft api.Drive, c api.DraftChange) (FileDiff, error) {
	f := FileDiff{ID: c.Entry.ID, Path: c.Entry.Path, Kind: SameDiff, From: c.Was}
	if !c.Entry.Deleted {
		f.To = &c.Entry
	}
	if c.Entry.Kind == api.File {
		on := [2]api.Drive{drive, draft}
		var from, to *api.Manifest
		if c.Was != nil {
			was := *c.Was
			if drive == nil {
				rev, err := sameContent(ctx, draft, was)
				if err != nil {
					return f, err
				}
				if rev == 0 {
					f.Kind, f.Summary = BinaryDiff, "What the drive has cannot be read with access to only the draft."
					return f, nil
				}
				on[0], was.Rev = draft, rev
			}
			m, err := on[0].Manifest(ctx, was.ID, was.Rev)
			if err != nil {
				return f, err
			}
			from = &m
		}
		if f.To != nil {
			m, err := draft.Manifest(ctx, c.Entry.ID, c.Entry.Rev)
			if err != nil {
				return f, err
			}
			to = &m
		}
		compared, err := compareOn(ctx, on, from, to)
		if err != nil {
			return f, err
		}
		compared.ID, compared.Path, compared.From, compared.To = f.ID, f.Path, f.From, f.To
		f = compared
	}
	moved := c.Was != nil && f.To != nil && c.Was.Path != c.Entry.Path
	switch {
	case moved && f.Kind == SameDiff:
		f.Summary = "Moved from " + c.Was.Path + "."
	case moved:
		f.Summary = "Moved from " + c.Was.Path + ". " + f.Summary
	case c.Kind == api.OpRestore:
		f.Summary = "Brought back from the trash."
	case c.Entry.Kind == api.Folder && c.Kind == api.OpMkdir:
		f.Summary = "New folder."
	case c.Entry.Kind == api.Folder && c.Kind == api.OpDelete:
		f.Summary = "Folder deleted."
	}
	return f, nil
}

// sameContent finds a version of a file with the same content, or returns 0.
func sameContent(ctx context.Context, d api.Drive, e api.Entry) (int64, error) {
	changes, err := changesOf(ctx, d, e.ID, 0)
	if isGone(err) {
		return 0, nil
	}
	for _, c := range changes {
		if !c.Entry.Deleted && c.Entry.CID == e.CID {
			return c.Entry.Rev, nil
		}
	}
	return 0, err
}
