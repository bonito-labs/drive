package store

import (
	"cmp"
	"context"
	"database/sql"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// One page of writers looks at this many commits, or finds this many writers.
const (
	maxWriterScan = 10 * maxScan
	maxWriters    = 10 * api.MaxPage
)

// writers answers History with who made the commits. ok is false when only the
// changes can tell: a filter can leave out all of a commit, and a change can
// name someone else to a caller who does not see the whole drive.
func (d *Drive) writers(ctx context.Context, opt api.HistoryOptions, most int) (page api.ChangePage, ok bool, err error) {
	if opt.ID != "" || opt.Path != "" || opt.User != "" || opt.Session != "" || opt.Until != nil {
		return page, false, nil
	}
	since, never := int64(math.MinInt64), false
	if t := opt.Since; t != nil {
		// UnixNano wraps outside the range of the stored clock.
		if never = t.After(time.Unix(0, math.MaxInt64)); !never && t.After(time.Unix(0, math.MinInt64)) {
			since = t.UnixNano()
		}
	}
	page.Changes = []api.Change{}
	err = d.view(ctx, func(a access) error {
		if ok = a.folder == ""; !ok || never {
			return nil
		}
		upTo := a.seq
		if opt.Before > 0 {
			upTo = min(upTo, opt.Before-1)
		}
		spans, err := a.tree.q.spans(d.n, 0, upTo)
		if err != nil {
			return err
		}
		oldest := map[api.Actor]int64{}
		scanned, last := 0, int64(0)
		for _, span := range slices.Backward(spans) {
			if page.More {
				break
			}
			if err := a.tree.q.each(`SELECT seq, time, user, name, label FROM commits WHERE drive = ? AND seq <= ? ORDER BY seq DESC`,
				[]any{span.drive, span.upTo}, func(rows *sql.Rows) (bool, error) {
					if scanned == most || len(oldest) == maxWriters {
						page.Next, page.More = last, true
						return false, ctx.Err()
					}
					var at int64
					var by api.Actor
					err := rows.Scan(&last, &at, &by.User, &by.Name, &by.Label)
					if scanned++; at >= since {
						oldest[by] = last
					}
					return true, err
				}); err != nil {
				return err
			}
		}
		page.Writers = slices.SortedFunc(maps.Keys(oldest), func(a, b api.Actor) int { return cmp.Compare(oldest[b], oldest[a]) })
		return nil
	})
	return page, ok, err
}
