package store

import (
	"fmt"
	"maps"

	"github.com/bonito-labs/drive/internal/api"
)

// Two requests can share one approval, or the second can find the first
// one's content already there. In either case, taking back the first save
// would also delete a file the second writer wanted.
func (c *commit) noteSharedCreates(ops []api.Op, results []api.OpResult) error {
	if c.drive <= 0 {
		return nil
	}
	for i, op := range ops {
		if op.Kind != api.OpPut || op.ID != "" || op.Base != 0 {
			continue
		}
		r := results[i]
		// Two ops in this request alone do not make two claims.
		repeat := r.Outcome == api.Applied && c.settling != nil && c.settling.repeated
		later := r.Outcome == api.Unchanged && r.Entry.Rev < c.seq
		if repeat || later {
			if err := c.noteSharedCreate(r.Entry); err != nil {
				return err
			}
		}
	}
	return nil
}

// Keep one marker for the original, live revision in a namespace outside
// the tok_ IDs. A queued delete can outlive the 90-day retry window, so
// the marker expires with the revision instead of with the answer.
func (c *commit) noteSharedCreate(e api.Entry) error {
	return c.t.exec(`INSERT INTO keys (drive, token, key, hash, result, refused, time)
		SELECT c.drive, 'shared-create', ?, X'', CAST('{}' AS BLOB), 0, ? FROM changes c INDEXED BY changes_now
		WHERE c.drive = ? AND c.id = ? AND c.seq = ? AND c.prev = 0 AND `+isLive+`
		ON CONFLICT DO NOTHING`, sharedKey(e), forever, c.drive, e.ID, e.Rev)
}

func sharedKey(e api.Entry) string { return fmt.Sprintf("%s/%d", e.ID, e.Rev) }

func (c *commit) forgetSharedCreate(e api.Entry) error {
	if c.drive <= 0 || e.Kind != api.File {
		return nil
	}
	return c.t.exec(`DELETE FROM keys WHERE drive = ? AND token = 'shared-create' AND key = ?`, c.drive, sharedKey(e))
}

// Recovery sends both ID and path with GuardHold. Check at delete time,
// including files below a recovered folder. The answer lookup may be older.
func (c *commit) takesBackShared(files []node) (bool, error) {
	for _, f := range files {
		if ok, err := c.t.sharedCreate(c.drive, f.Entry); err != nil || ok {
			return ok, err
		}
	}
	return false, nil
}

func (q *conn) sharedCreate(drive int64, e api.Entry) (bool, error) {
	var one int
	return q.get(`SELECT 1 FROM keys WHERE drive = ? AND token = 'shared-create' AND key = ?`,
		[]any{drive, sharedKey(e)}, &one)
}

// A later approval need not advance the drive. Check every actual deletion,
// including files taken along with a folder, inside the write transaction.
func (c *commit) checkSharedUndo(want map[string]int64) error {
	got := map[string]int64{}
	for _, f := range c.gone {
		// An earlier op in this batch may have moved or edited the file.
		// The marker and review both refer to its pre-commit revision.
		if f.Rev == c.seq {
			base, err := c.base(f)
			if err != nil {
				return err
			}
			f.Rev = base
		}
		shared, err := c.t.sharedCreate(c.drive, f.Entry)
		if err != nil {
			return err
		}
		if shared {
			got[f.ID] = f.Rev
		}
	}
	if !maps.Equal(got, want) {
		return api.Errorf(api.CodeStale, "The files requested by another save changed. Review this undo again.")
	}
	return nil
}
