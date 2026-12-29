package store

import (
	"context"
	"strings"
)

// DraftReviewKey lets the event stream notice a change without loading the
// contents of every draft. Only people who can accept see requests.
func (d *Drive) DraftReviewKey(ctx context.Context) (string, error) {
	if d.n < 0 || d.by == nil || d.by.agent != nil {
		return "", nil
	}
	var key string
	err := d.s.read(ctx, func(q *conn) error {
		c, err := d.by.caller(q)
		if err != nil {
			return err
		}
		on, err := q.access(c, d.n)
		if err != nil || mayAccept(c, on) != nil {
			return err
		}
		asks, err := q.ids(`SELECT f.n || ':' || d.seq || ':' || COALESCE(CAST(f.creator AS TEXT) ->> '$.round', 0)
			FROM drafts f JOIN drives d ON d.n = f.n
			JOIN members m ON m.drive = f.parent AND m.user = (CAST(f.creator AS TEXT) ->> '$.asked.by.user')
			WHERE f.parent = ? AND d.deleted IS NULL AND m.role IN ('owner', 'editor')
				AND (CAST(f.creator AS TEXT) ->> '$.asked.seq') = d.seq ORDER BY f.n`, d.n)
		key = strings.Join(asks, "\n")
		return err
	})
	return key, err
}
