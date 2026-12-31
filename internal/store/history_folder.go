package store

import "github.com/bonito-labs/drive/internal/names"

// readFirst is how many of the newest changes the history of a folder reads from
// the log before it looks for the commits that are about the folder. A folder
// that much happens in has a full page by then. The look goes through no more
// versions than that, so one in vain costs little, and the next comes after five
// times as many.
const readFirst = 1000

// maxCommits is how many commits a page goes past to find those about a folder.
const maxCommits = 100_000

// isMixed is what a commit needs one change of to have a story.
const isMixed = `(until = seq OR kind = 'folder' AND op IN ('move', 'delete', 'restore'))`

// aboutFolder limits a query that reads commits k first to those of a span that
// can tell the caller something: one that changed any of these entries, or one
// that can be too much to tell. The span may go further back than floor.
func (sc *scope) aboutFolder(at span, ids []string) (where string, args []any, floor int64) {
	// For each change a story goes up from an entry at most 8 times, and reads
	// each folder on the way at most twice, from a draft and its drive.
	const most = 8 * (names.MaxPath/2 + 1) * (2*readSteps + 1)
	floor = max(at.after, at.upTo-maxCommits)
	only, arg := oneOf(ids)
	return ` AND k.seq <= ? AND k.seq > ? AND (k.seq IN (SELECT c.seq FROM changes c INDEXED BY changes_id WHERE c.drive = ?` + only + `)
		OR EXISTS (SELECT 1 FROM changes WHERE drive = k.drive AND seq = k.seq AND n >= ?)
		AND EXISTS (SELECT 1 FROM changes WHERE drive = k.drive AND seq = k.seq AND ` + isMixed + `))`,
		[]any{at.upTo, floor, at.drive, arg, sc.budget / most}, floor
}
