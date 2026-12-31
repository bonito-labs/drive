// Package history takes changes back, compares revisions and says what a file
// was made from. It works over any api.Drive.
package history

import (
	"context"
	"sync"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/merge"
)

// Step is what was done, or not done, to one entry.
type Step struct {
	ID     string `json:"id"`
	Path   string `json:"path"`
	Action Action `json:"action"`
	Text   string `json:"text"` // one plain sentence
	// Lines of a file that was only partly undone, where the change stays,
	// as they are numbered afterwards: "4" or "12-13, 40".
	Lines string `json:"lines,omitempty"`

	SharedCreate bool `json:"shared_create,omitempty"` // Undo trashes a file another save requested
}

// Action is one kind of step.
type Action string

const (
	Restored Action = "restored" // brought back from the trash
	Reverted Action = "reverted" // has an earlier content again
	Merged   Action = "merged"   // the change is out and later edits are kept
	Deleted  Action = "deleted"  // moved to the trash
	Moved    Action = "moved"    // back at an earlier place
	Left     Action = "left"     // not touched
)

// Result says what was changed. For a dry run it is what would be.
type Result struct {
	Seqs    []int64 `json:"seqs"`    // the commits that were taken back, oldest first
	Commits []int64 `json:"commits"` // the commits this made, none for a dry run
	Done    []Step  `json:"done"`
	Left    []Step  `json:"left"` // what a person has to look at
	Review  string  `json:"review,omitempty"`
	// Scope says whose saves an undo of a session or a person covers.
	Scope string `json:"scope,omitempty"`
}

// visibleHistory follows a folder reader's cursor past pages with no
// visible changes. The store can reach its scan limit before it finds one.
// Only a page with More false establishes that the history is exhausted.
func visibleHistory(ctx context.Context, d api.Drive, opt api.HistoryOptions) (api.ChangePage, error) {
	for {
		page, err := d.History(ctx, opt)
		if err != nil {
			return api.ChangePage{}, err
		}
		if err := checkCursor(page, opt.Before); err != nil {
			return api.ChangePage{}, err
		}
		if len(page.Changes) > 0 || len(page.Writers) > 0 || !page.More {
			return page, nil
		}
		opt.Before = page.Next
	}
}

// changesOf reads the history of one entry, newest first, back to the change
// before from.
func changesOf(ctx context.Context, d api.Drive, id string, from int64) ([]api.Change, error) {
	return entryHistory(ctx, d, id, from, false)
}

func entryHistory(ctx context.Context, d api.Drive, id string, from int64, forUndo bool) ([]api.Change, error) {
	var all []api.Change
	for before := int64(0); ; {
		page, err := visibleHistory(ctx, d, api.HistoryOptions{ID: id, Before: before, ForUndo: forUndo && before == 0})
		if err != nil {
			return nil, err
		}
		all = append(all, page.Changes...)
		if !page.More || page.Changes[len(page.Changes)-1].Seq < from {
			return all, nil
		}
		before = page.Next
	}
}

// each calls f for 0 to n-1, a few at a time, and returns the first error.
func each(ctx context.Context, n int, f func(ctx context.Context, i int) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	slots := make(chan struct{}, 8)
	var wait sync.WaitGroup
	for i := range n {
		slots <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wait.Go(func() {
			defer func() { <-slots }()
			if err := f(ctx, i); err != nil {
				cancel(err)
			}
		})
	}
	wait.Wait()
	return context.Cause(ctx)
}

// content is what a file holds: a revision of it, or text that was just merged.
type content struct {
	cid  string
	size int64
	rev  int64
	exec bool   // whether that revision may be run
	data []byte // set when rev is 0
}

func contentOf(data []byte) content {
	var blocks []string
	for start := 0; start < len(data); start += api.BlockSize {
		blocks = append(blocks, api.HashBlock(data[start:min(len(data), start+api.BlockSize)]))
	}
	return content{cid: api.ContentID(int64(len(data)), blocks), size: int64(len(data)), data: data}
}

func (c content) read(ctx context.Context, d api.Drive, id string) ([]byte, error) {
	if c.rev == 0 {
		return c.data, nil
	}
	_, data, err := api.ReadFile(ctx, d, id, c.rev, merge.MaxSize)
	return data, err
}

func isGone(err error) bool { return api.CodeOf(err) == api.CodeNotFound }

// who names an actor the way history shows it.
func who(a api.Actor) string {
	switch {
	case a.Name == "" && a.Label == "":
		return "someone"
	case a.Label == "":
		return a.Name
	case a.Name == "":
		return a.Label
	}
	return a.Name + " (" + a.Label + ")"
}
