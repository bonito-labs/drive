package history

import (
	"context"
	"slices"
	"sync"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
)

// maxCatchUp is how many pages of changes to read before it is as well to
// forget everything.
const maxCatchUp = 20

// reread keeps what one plan of an undo read for the next, which is made after
// every batch. Info brings it up to date with the changes since.
type reread struct {
	api.Drive
	mu      sync.Mutex
	info    api.DriveInfo
	commits map[int64][]api.Change
	entries map[string]entryLog
	stats   map[string]api.Entry
	folders map[string]api.EntryPage // by path
	in      map[string]string        // the folder that an entry was listed in
}

// entryLog is the history of an entry as it was read, and what came later.
type entryLog struct {
	page  api.ChangePage
	since []api.Change // oldest first
}

func (r *reread) forget(info api.DriveInfo) {
	r.info = info
	r.commits, r.entries = map[int64][]api.Change{}, map[string]entryLog{}
	r.stats, r.folders, r.in = map[string]api.Entry{}, map[string]api.EntryPage{}, map[string]string{}
}

// keeps is false for a folder reader, to whom an entry can look different
// without a change that names it.
func (r *reread) keeps() bool { return r.info.ID != "" && r.info.Prefix == "" }

func (r *reread) Info(ctx context.Context) (api.DriveInfo, error) {
	info, err := r.Drive.Info(ctx)
	if err != nil {
		return info, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.keeps() || info.ID != r.info.ID || info.Epoch != r.info.Epoch || info.Prefix != "" || info.Seq < r.info.Seq || !r.catchUp(ctx, info) {
		r.forget(info)
	}
	return info, nil
}

func (r *reread) catchUp(ctx context.Context, info api.DriveInfo) bool {
	if r.info.Seq == info.Seq {
		return true
	}
	for range maxCatchUp {
		page, err := r.Drive.Changes(ctx, r.info.Seq, api.MaxPage)
		if err != nil || page.Snapshot == nil || page.Snapshot.Epoch != info.Epoch || page.Snapshot.Seq < info.Seq || page.Next <= r.info.Seq {
			return false
		}
		for _, c := range page.Changes {
			r.follow(c)
		}
		r.info.Seq = page.Next
		if !page.More {
			return r.info.Seq >= info.Seq
		}
	}
	return false
}

func (r *reread) follow(c api.Change) {
	// It may have been read after this change already.
	if log, ok := r.entries[c.Entry.ID]; ok && c.Seq > log.page.Changes[0].Seq {
		log.since = append(log.since, c)
		r.entries[c.Entry.ID] = log
	}
	if c.Entry.Kind == api.Folder && (c.Kind != api.OpMkdir || c.PrevRev != 0) {
		// The paths of all that is in it changed too.
		clear(r.stats)
		clear(r.folders)
		return
	}
	delete(r.stats, c.Entry.ID)
	if folder, ok := r.in[c.Entry.ID]; ok {
		delete(r.folders, folder)
	}
	folder, _ := names.Split(c.Entry.Path)
	delete(r.folders, folder)
}

// Changes keeps the commits that are asked for one by one.
func (r *reread) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	r.mu.Lock()
	had, ok := r.commits[after+1]
	r.mu.Unlock()
	if ok && limit == 1 {
		return api.ChangePage{Changes: had, Next: after + 1, More: true}, nil
	}
	page, err := r.Drive.Changes(ctx, after, limit)
	if err == nil && limit == 1 && len(page.Changes) > 0 && page.Changes[0].Seq == after+1 {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.keeps() {
			r.commits[after+1] = page.Changes
		}
	}
	return page, err
}

func (r *reread) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	newest := opt == api.HistoryOptions{ID: opt.ID, ForUndo: true}
	if newest {
		r.mu.Lock()
		log, ok := r.entries[opt.ID]
		r.mu.Unlock()
		if ok {
			return log.now(), nil
		}
	}
	page, err := r.Drive.History(ctx, opt)
	if err != nil || len(page.Changes) == 0 {
		return page, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case !r.keeps():
	case newest:
		r.entries[opt.ID] = entryLog{page: page}
	case opt == api.HistoryOptions{User: opt.User, Session: opt.Session, Before: opt.Before}:
		// All changes of a commit are by one writer, so these are whole commits.
		seq := int64(0)
		for _, c := range slices.Backward(page.Changes) {
			if c.Seq != seq {
				seq, r.commits[c.Seq] = c.Seq, nil
			}
			r.commits[c.Seq] = append(r.commits[c.Seq], c)
		}
	}
	return page, nil
}

func (l entryLog) now() api.ChangePage {
	page := l.page
	if len(l.since) == 0 {
		return page
	}
	page.Changes = make([]api.Change, 0, len(l.since)+len(l.page.Changes))
	for _, c := range slices.Backward(l.since) {
		page.Changes = append(page.Changes, c)
	}
	page.Changes = append(page.Changes, l.page.Changes...)
	page.Changes[len(l.since)].SharedCreate = false // only the newest change can have it
	return page
}

func (r *reread) StatID(ctx context.Context, id string) (api.Entry, error) {
	r.mu.Lock()
	e, ok := r.stats[id]
	r.mu.Unlock()
	if ok {
		return e, nil
	}
	e, err := r.Drive.StatID(ctx, id)
	if err == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.keeps() {
			r.stats[id] = e
		}
	}
	return e, err
}

func (r *reread) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	whole := opt == api.ListOptions{Folder: opt.Folder}
	if whole {
		r.mu.Lock()
		page, ok := r.folders[opt.Folder]
		r.mu.Unlock()
		if ok {
			return page, nil
		}
	}
	page, err := r.Drive.List(ctx, opt)
	if err == nil && whole && page.Cursor == "" {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.keeps() {
			r.folders[opt.Folder] = page
			for _, e := range page.Entries {
				r.in[e.ID] = opt.Folder
			}
		}
	}
	return page, err
}

// Commit forgets everything when it is refused. The refusal can be about
// something that no change shows, such as another request for the same file.
// It does so too when nothing changed, as the same plan would come again.
func (r *reread) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	result, err := r.Drive.Commit(ctx, req)
	if err != nil || !slices.ContainsFunc(result.Results, func(one api.OpResult) bool { return one.Outcome != api.Unchanged }) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.forget(api.DriveInfo{})
	}
	return result, err
}
