package history

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"unicode/utf8"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

const (
	maxAppendPages  = 5  // of up to api.MaxPage changes each
	maxAppendChecks = 64 // each reads at most one block
)

// AppendEvidence is what the history of a file says about one batch of lines.
// It never says that a certain request arrived, that the lines are still in the
// file, or that sending them again is safe: a request can arrive after Through.
type AppendEvidence struct {
	Matches []int64 `json:"matches"` // every matching revision found, oldest first
	Through int64   `json:"through"` // the drive's seq up to which history was looked at
	// Complete is false if any change to the file after the given revision, up
	// to Through, could not be inspected. Then there may be other matches.
	Complete bool `json:"complete"`
}

// CheckAppend finds the commits after a revision of a file in which this user
// and session added exactly these lines at its end and changed nothing else. As
// for an append, a final newline is added to the lines if needed. It only reads.
//
// Someone limited to a folder cannot tell whether a commit also changed something
// elsewhere, so for them it finds nothing and Complete is false.
func CheckAppend(ctx context.Context, d api.Drive, id string, after int64, user, session string, lines []byte) (AppendEvidence, error) {
	var none AppendEvidence
	switch {
	case id == "" || after <= 0 || names.Line(id) != id:
		return none, api.Errorf(api.CodeInvalid, "Give the id of the file and a revision it had before the append.")
	case user == "" || session == "" || names.Line(user) != user || names.Line(session) != session:
		return none, api.Errorf(api.CodeInvalid, "Give the user id and the session of the writer as history has them.")
	case len(lines) == 0 || !utf8.Valid(lines) || bytes.IndexByte(lines, 0) >= 0:
		return none, api.Errorf(api.CodeInvalid, "Give one or more lines of UTF-8 text.")
	}
	if lines[len(lines)-1] != '\n' {
		lines = append(slices.Clip(lines), '\n')
	}
	if len(lines) > api.MaxInline {
		return none, api.Errorf(api.CodeTooLarge, "An append has at most %d bytes, including the final newline.", api.MaxInline)
	}

	start, err := d.Info(ctx)
	if err != nil {
		return none, err
	}
	found := AppendEvidence{Matches: []int64{}, Through: start.Seq}
	if start.Prefix != "" {
		return found, nil
	}
	changes, complete, err := appendHistory(ctx, d, id, after, start.Seq)
	if err != nil {
		return none, err
	}
	found.Complete = complete
	checks := 0
	for i := len(changes) - 2; i >= 0; i-- {
		c, prev := changes[i], changes[i+1]
		if c.Seq == prev.Seq {
			continue // the commit changed the file twice
		}
		if c.PrevRev != prev.Seq || c.Kind == api.OpPut &&
			(c.Entry.Actor.User == "" || !api.ValidHash(c.Entry.CID)) {
			found.Complete = false
			continue
		}
		if c.Kind != api.OpPut || c.Undo || c.Draft != "" || c.Past != nil ||
			c.Entry.Actor.User != user || c.Entry.Actor.Session != session ||
			prev.Entry.Deleted || c.Entry.Deleted || c.Entry.Exec != prev.Entry.Exec ||
			c.Entry.Size-prev.Entry.Size != int64(len(lines)) {
			continue
		}
		if checks == maxAppendChecks {
			found.Complete = false
			break
		}
		checks++
		match, known, err := addsOnly(ctx, d, prev.Entry, c.Entry, lines)
		if err == nil && match {
			match, known, err = isAlone(ctx, d, c)
		}
		if err != nil {
			return none, err
		}
		if !known {
			found.Complete = false
		} else if match {
			found.Matches = append(found.Matches, c.Seq)
		}
	}

	end, err := d.Info(ctx)
	if err != nil {
		return none, err
	}
	if end.ID != start.ID || end.Epoch != start.Epoch || end.Seq < start.Seq || end.Prefix != "" {
		return AppendEvidence{Matches: []int64{}, Through: start.Seq}, nil
	}
	return found, nil
}

// Read by ID, newest first, including the starting revision. History never
// splits a commit, so a later page must start strictly below the cursor.
func appendHistory(ctx context.Context, d api.Drive, id string, after, upTo int64) (all []api.Change, complete bool, err error) {
	complete = true
	before := upTo + 1
	for range maxAppendPages {
		page, err := d.History(ctx, api.HistoryOptions{ID: id, Before: before, Limit: api.MaxPage})
		if err != nil {
			return nil, false, err
		}
		if len(page.Changes) == 0 {
			complete = false
		}
		for _, c := range page.Changes {
			if c.Entry.ID != id || c.Entry.Kind != api.File || c.Entry.Rev != c.Seq || c.Seq >= before ||
				len(all) > 0 && c.Seq > all[len(all)-1].Seq {
				return all, false, nil
			}
			all = append(all, c)
			if c.Seq <= after {
				return all, complete && c.Seq == after && !c.Entry.Deleted, nil
			}
		}
		if !page.More || page.Next <= 0 || page.Next >= before {
			break
		}
		before = page.Next
	}
	return all, false, nil
}

// addsOnly reports whether next is prev with these lines at its end. The blocks
// before the last one of prev only need their names compared. known is false if
// prev cannot be read any more.
func addsOnly(ctx context.Context, d api.Drive, prev, next api.Entry, lines []byte) (match, known bool, err error) {
	r, err := api.OpenFile(ctx, d, prev.ID, prev.Rev)
	if err != nil {
		return false, false, unlessLost(err)
	}
	if r.Entry.ID != prev.ID || r.Entry.Rev != prev.Rev || r.Entry.Size != prev.Size ||
		api.ContentID(prev.Size, r.Blocks) != prev.CID {
		return false, false, nil
	}
	var blocks []string
	var tail []byte
	if last := len(r.Blocks) - 1; last >= 0 {
		blocks = slices.Clone(r.Blocks[:last])
		tail = make([]byte, api.BlockLen(prev.Size, int64(last)))
		if _, err := r.ReadAt(tail, int64(last)*api.BlockSize); err != nil {
			return false, false, unlessLost(err)
		}
		if tail[len(tail)-1] != '\n' {
			return false, true, nil
		}
	}
	for block := range slices.Chunk(append(tail, lines...), api.BlockSize) {
		blocks = append(blocks, api.HashBlock(block))
	}
	return api.ContentID(next.Size, blocks) == next.CID, true, nil
}

// isAlone reports whether a change is the only one in its commit.
func isAlone(ctx context.Context, d api.Drive, c api.Change) (alone, known bool, err error) {
	page, err := d.Changes(ctx, c.Seq-1, 1)
	if err != nil {
		return false, false, err
	}
	n, seen := 0, false
	for _, other := range page.Changes {
		if other.Seq == c.Seq {
			n++
			if other.Entry.ID == c.Entry.ID && other.Entry.CID == c.Entry.CID && other.Entry.Actor == c.Entry.Actor &&
				other.Kind == c.Kind && other.PrevRev == c.PrevRev {
				seen = true
			}
		}
	}
	return n == 1, seen, nil
}

// unlessLost drops an error that says that content is gone or damaged.
func unlessLost(err error) error {
	var refusal *api.Error
	if errors.As(err, &refusal) && (refusal.Code == api.CodeNotFound || refusal.Code == api.CodeInternal) {
		return nil
	}
	return err
}
