package server

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
	"github.com/bonito-labs/drive/internal/store"
)

const (
	// working is how long an agent counts as at work after it last asked for something.
	working   = 5 * time.Minute
	liveFiles = 20 // of one agent
	liveMost  = 50 // agents of one person in one drive
)

// Working is an agent that used a drive a moment ago.
type Working struct {
	Token   string        `json:"token,omitempty"` // for the person whose agent it is, who can end it
	Actor   api.Actor     `json:"actor"`
	Draft   string        `json:"draft,omitempty"` // name of the draft it works in
	Started time.Time     `json:"started"`
	Last    time.Time     `json:"last"`
	Files   []WorkingFile `json:"files"` // newest first
}

// WorkingFile is a file that an agent read or changed.
type WorkingFile struct {
	ID   string    `json:"id"`
	Path string    `json:"path"`
	Did  string    `json:"did"` // read, changed or deleted
	Time time.Time `json:"time"`
}

// live remembers what agents did in the last minutes. It is only for showing, so it is not stored.
type live struct {
	mu     sync.Mutex
	now    func() time.Time
	drives map[string]map[string]*Working // by drive or draft, then by token
	drafts map[string]string              // the drive of each draft that an agent opened
}

func (l *live) did(drive, token string, actor api.Actor, files ...WorkingFile) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now().UTC()
	all := l.drives[drive]
	w := all[token]
	if w == nil || now.Sub(w.Last) > working {
		for id, other := range all {
			if now.Sub(other.Last) > working {
				delete(all, id)
			}
		}
		oldest, theirs := "", 0
		for id, other := range all {
			if other.Actor.User != actor.User {
				continue
			}
			if theirs++; oldest == "" || other.Last.Before(all[oldest].Last) {
				oldest = id
			}
		}
		if theirs >= liveMost {
			delete(all, oldest)
		}
		if all == nil {
			all = map[string]*Working{}
			l.drives[drive] = all
		}
		w = &Working{Token: token, Started: now}
		all[token] = w
	}
	w.Last, w.Actor = now, actor
	for _, file := range files {
		if i := slices.IndexFunc(w.Files, func(f WorkingFile) bool { return f.ID == file.ID }); i >= 0 {
			w.Files = slices.Delete(w.Files, i, i+1)
		} else if len(w.Files) == liveFiles {
			w.Files = w.Files[:liveFiles-1]
		}
		file.Time = now
		w.Files = slices.Insert(w.Files, 0, file)
	}
}

func (l *live) of(drive string) []Working {
	l.mu.Lock()
	defer l.mu.Unlock()
	var all []Working
	for _, w := range l.drives[drive] {
		if l.now().Sub(w.Last) <= working {
			c := *w
			c.Files = slices.Clone(w.Files)
			all = append(all, c)
		}
	}
	return all
}

// busy finds the drafts of a drive that agents work in.
func (l *live) busy(drive string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var drafts []string
	for draft, all := range l.drives {
		if l.drafts[draft] != drive {
			continue
		}
		for _, w := range all {
			if l.now().Sub(w.Last) <= working {
				drafts = append(drafts, draft)
				break
			}
		}
	}
	return drafts
}

// open opens a drive, and watches what is done with it when an agent asks.
func (l *live) open(ctx context.Context, a *store.Account, name string) (api.Drive, error) {
	d, err := a.Open(ctx, name)
	if err != nil {
		return nil, err
	}
	actor, token := a.Agent()
	of, ok := d.(*store.Drive)
	if token == "" || !ok {
		return d, nil
	}
	if drive := of.DraftOf(); drive != "" {
		l.mu.Lock()
		l.drafts[of.ID()] = drive
		l.mu.Unlock()
	}
	return watched{of, func(files ...WorkingFile) { l.did(of.ID(), token, actor, files...) }}, nil
}

type watched struct {
	*store.Drive
	did func(files ...WorkingFile)
}

func (w watched) Stat(ctx context.Context, path string) (api.Entry, error) {
	w.did()
	return w.Drive.Stat(ctx, path)
}

func (w watched) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	w.did()
	return w.Drive.List(ctx, opt)
}

func (w watched) Folders(ctx context.Context, folder, id, cursor string, limit int) (store.FolderPage, error) {
	w.did()
	return w.Drive.Folders(ctx, folder, id, cursor, limit)
}

func (w watched) Grep(ctx context.Context, opt api.GrepOptions) (api.GrepPage, error) {
	w.did()
	return w.Drive.Grep(ctx, opt)
}

func (w watched) Search(ctx context.Context, opt api.SearchOptions) (api.SearchPage, error) {
	w.did()
	return w.Drive.Search(ctx, opt)
}

func (w watched) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	m, err := w.Drive.Manifest(ctx, id, rev)
	if err == nil {
		w.did(WorkingFile{ID: m.Entry.ID, Path: m.Entry.Path, Did: "read"})
	}
	return m, err
}

func (w watched) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	result, err := w.Drive.Commit(ctx, req)
	w.did()
	if err != nil || req.AnswerFor != nil {
		return result, err
	}
	for _, r := range result.Results {
		if r.Outcome == api.Unchanged {
			continue
		}
		did := "changed"
		if r.Entry.Deleted {
			did = "deleted"
		}
		w.did(WorkingFile{ID: r.Entry.ID, Path: r.Entry.Path, Did: did})
	}
	return result, nil
}

type agentAccount struct {
	*store.Account
	live *live
}

func (a agentAccount) Open(ctx context.Context, drive string) (api.Drive, error) {
	return a.live.open(ctx, a.Account, drive)
}

func (s *Server) liveRoutes(_ *http.ServeMux, account func(string, accountFunc)) {
	account("GET /v1/drives/{d}/live", s.getLive)
	account("GET /v1/drives/{d}/inputs", getInputs)
	account("GET /v1/drives/{d}/latest", getLatest)
	account("GET /v1/drives/{d}/recent", getRecent)
	account("GET /v1/drives/{d}/folders", getFolders)
}

// getLive answers what agents are doing, as far as the caller sees the files.
func (s *Server) getLive(w http.ResponseWriter, r *http.Request, a api.Account) error {
	ctx := r.Context()
	d, err := a.Open(ctx, r.PathValue("d"))
	if err != nil {
		return err
	}
	info, err := d.Info(ctx)
	if err != nil {
		return err
	}
	me, err := a.Me(ctx)
	if err != nil {
		return err
	}
	tokens, err := a.Tokens(ctx)
	if err != nil {
		return err
	}
	all := []Working{}
	add := func(d api.Drive, id, draft string) error {
		for _, one := range s.live.of(id) {
			mine := slices.ContainsFunc(tokens, func(t api.TokenInfo) bool { return t.ID == one.Token })
			if !mine {
				if one.Actor.User == me.User.ID && me.Token.Kind == api.DeviceToken {
					continue // it has ended, or it would be in the list
				}
				one.Token = ""
			}
			seen := []WorkingFile{}
			for _, f := range one.Files {
				e, err := d.StatID(ctx, f.ID)
				if err == nil {
					f.Path = e.Path
				} else if api.CodeOf(err) != api.CodeNotFound {
					return err
				} else if f.Did != "deleted" || info.Prefix != "" { // where it was may be none of this caller's business
					continue
				}
				seen = append(seen, f)
			}
			if len(seen) == 0 && info.Prefix != "" {
				continue
			}
			if info.Prefix != "" { // no word of when it worked elsewhere
				one.Last, one.Started = seen[0].Time, seen[len(seen)-1].Time
				if s.live.now().Sub(one.Last) > working {
					continue
				}
			}
			one.Files, one.Draft = seen, draft
			all = append(all, one)
		}
		return nil
	}
	if err := add(d, info.ID, ""); err != nil {
		return err
	}
	for _, id := range s.live.busy(info.ID) {
		inside, err := a.Open(ctx, id)
		var draft api.DriveInfo
		if err == nil {
			draft, err = inside.Info(ctx)
		}
		if err != nil && api.CodeOf(err) == api.CodeNotFound {
			continue // dropped, or not for this caller
		} else if err != nil {
			return err
		}
		if err := add(inside, id, draft.Name); err != nil {
			return err
		}
	}
	slices.SortFunc(all, func(x, y Working) int { return y.Last.Compare(x.Last) })
	return replyList(w, "working", all, nil)
}

func getFolders(w http.ResponseWriter, r *http.Request, a api.Account) error {
	d, err := a.Open(r.Context(), r.PathValue("d"))
	if err != nil {
		return err
	}
	on, ok := d.(interface {
		Folders(context.Context, string, string, string, int) (store.FolderPage, error)
	})
	if !ok {
		return api.Errorf(api.CodeInvalid, "This server cannot list folders.")
	}
	q := readQuery(r)
	limit := int(q.number("limit", 0))
	if q.err != nil {
		return q.err
	}
	page, err := on.Folders(r.Context(), q.Get("folder"), q.Get("id"), q.Get("cursor"), limit)
	return reply(w, page, err)
}

func getRecent(w http.ResponseWriter, r *http.Request, a api.Account) error {
	d, err := a.Open(r.Context(), r.PathValue("d"))
	if err != nil {
		return err
	}
	on, ok := d.(interface {
		RecentFiles(context.Context, string, string) ([]store.RecentFile, error)
	})
	if !ok {
		return api.Errorf(api.CodeInvalid, "This server cannot list recent files.")
	}
	query := r.URL.Query()
	files, err := on.RecentFiles(r.Context(), query.Get("folder"), query.Get("id"))
	return replyList(w, "files", files, err)
}

// getLatest says who changed something in each of these folders last.
func getLatest(w http.ResponseWriter, r *http.Request, a api.Account) error {
	d, err := a.Open(r.Context(), r.PathValue("d"))
	if err != nil {
		return err
	}
	on, ok := d.(interface {
		Latest(context.Context, []string) (map[string]store.Touch, error)
	})
	if !ok {
		return api.Errorf(api.CodeInvalid, "This server does not know who worked in a folder.")
	}
	latest, err := on.Latest(r.Context(), r.URL.Query()["folder"])
	return reply(w, latest, err)
}

// getInputs says what a version of a file was made from, and what of that changed since.
func getInputs(w http.ResponseWriter, r *http.Request, a api.Account) error {
	d, err := a.Open(r.Context(), r.PathValue("d"))
	if err != nil {
		return err
	}
	rev := int64(0)
	if text := r.URL.Query().Get("rev"); text != "" {
		if rev, err = strconv.ParseInt(text, 10, 64); err != nil || rev < 0 {
			return api.Errorf(api.CodeInvalid, "rev must be a whole number.")
		}
	}
	origin, err := history.Inputs(r.Context(), d, r.URL.Query().Get("id"), rev)
	return reply(w, origin, err)
}
