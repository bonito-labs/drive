package history

import (
	"bytes"
	"context"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
)

// UndoPreview retains the recorded identities and the exact versions used to
// plan an undo. A merged result may exist only in memory.
type UndoPreview struct {
	Actors   map[int64]api.Actor
	Imported map[int64]bool // drive commits with visible import metadata
	targets  map[string]*target
}

// Diff compares the current and planned text for a small, in-place edit.
// Missing or non-text revisions should not prevent the usual file preview.
func (p *UndoPreview) Diff(ctx context.Context, d api.Drive, step Step) (FileDiff, bool) {
	t := p.targets[step.ID]
	if t == nil {
		return FileDiff{}, false
	}
	var sides [2][]byte
	for i, c := range []content{t.now.content, t.want.content} {
		if c.size > api.MaxInline {
			return FileDiff{}, false
		}
		data, err := c.read(ctx, d, t.id)
		if err != nil || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return FileDiff{}, false
		}
		sides[i] = data
	}
	return Against(step.Path, sides[0], sides[1]), true
}
