package cli

import (
	"context"
	"errors"
	"slices"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// The comparison can only read drive metadata. It needs neither file
// contents nor a way to publish changes.
type offlineMetadata interface {
	Info(context.Context) (api.DriveInfo, error)
	List(context.Context, api.ListOptions) (api.EntryPage, error)
}

// compareOfflineServer reads metadata at one commit. StatID has no as-of
// option, so list the caller's visible drive once to find entries that moved
// out of the selected folder. Keep only matches, replacements and additions.
func compareOfflineServer(ctx context.Context, d offlineMetadata, r offlineReceipt, local []offlineRow) ([]offlineRow, int64, error) {
	info, err := d.Info(ctx)
	if err != nil {
		return nil, 0, err
	}
	switch {
	case info.ID != r.Drive:
		return nil, 0, errors.New("This is a different drive. Compare with the original drive.")
	case info.Epoch != r.Epoch:
		return nil, 0, errors.New("The drive epoch changed. Keep your edits and review the restored drive separately.")
	case info.Seq < r.Seq:
		return nil, 0, errors.New("The drive is older than this export. Keep your edits and check the drive history.")
	case info.Prefix != r.Prefix:
		return nil, 0, errors.New("The folder covered by this access changed. Check the original access before comparing.")
	}

	rows := slices.Clone(local)
	byID, byPath := make(map[string]int, len(r.Entries)), make(map[string]int, len(r.Entries))
	for i, row := range rows {
		if row.ID != "" { // Local extras have no server identity.
			byID[row.ID], byPath[row.Path] = i, i
		}
	}
	// Listings are in path order. A selected folder's ID tells us its
	// current path before any of its children, even after a parent moved.
	scope, found := r.Part, r.Part == ""
	var previous string
	var extras []offlineRow
	err = eachOfflineEntry(ctx, d, info, api.ListOptions{Recursive: true}, func(e api.Entry) error {
		if e.ID == "" || e.Path <= previous {
			return errors.New("The drive returned an incomplete or out-of-order listing.")
		}
		previous = e.Path
		at, occupied := byPath[e.Path]
		if occupied && rows[at].ID != e.ID {
			rows[at].ReplacementID = e.ID
		}

		i, known := byID[e.ID]
		if !known {
			if occupied || found && names.Within(e.Path, scope) {
				extras = append(extras, offlineRow{
					offlineEntry: offlineEntry{Kind: e.Kind}, ServerStatus: "extra",
					CurrentID: e.ID, CurrentPath: e.Path, CurrentRev: e.Rev, CurrentCID: e.CID,
				})
			}
			return nil
		}
		row := &rows[i]
		if e.Kind != row.Kind || e.Rev < row.Rev || row.CurrentID != "" {
			return errors.New("The drive returned inconsistent entries for this snapshot.")
		}
		if row.Local == "." {
			scope, found = e.Path, true
		}
		row.CurrentID, row.CurrentPath, row.CurrentRev, row.CurrentCID = e.ID, e.Path, e.Rev, e.CID
		// A direct move can advance rev without touching the bytes. Moving
		// a parent can change the path without advancing this entry's rev.
		changed := e.CID != row.CID || e.Size != row.Size
		switch {
		case e.Path != row.Path && changed:
			row.ServerStatus = "moved_changed"
		case e.Path != row.Path:
			row.ServerStatus = "moved"
		case changed || e.Rev != row.Rev:
			row.ServerStatus = "changed"
		default:
			row.ServerStatus = "matched"
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	after, err := d.Info(ctx)
	if err != nil {
		return nil, 0, err
	}
	if after.ID != info.ID || after.Epoch != info.Epoch || after.Prefix != info.Prefix || after.Seq < info.Seq {
		return nil, 0, errors.New("The drive or access changed during comparison. Check the drive and try again.")
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	for i := range rows {
		row := &rows[i]
		if row.ID != "" && row.CurrentID == "" {
			// A scoped listing cannot distinguish deletion from loss of access.
			row.ServerStatus = "missing"
			if row.ReplacementID != "" {
				row.ServerStatus = "replaced"
			}
		}
	}
	for _, extra := range extras {
		if i, ok := byPath[extra.CurrentPath]; ok && rows[i].ServerStatus == "replaced" {
			continue // Already reported against the original path.
		}
		rows = append(rows, extra)
	}
	return rows, info.Seq, nil
}
