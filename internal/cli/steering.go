package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/names"
	"github.com/bonito-labs/drive/internal/rules"
)

const (
	maxSteering  = 10000
	steeringWait = 500 * time.Millisecond // what a mount waits at most to tell of them
)

// steeringWatch keeps which files of a mounted drive agents and programs follow.
// It reads along with the listing and the changes that the mount asks for, so
// the drive is not searched, and works in the background.
type steeringWatch struct {
	ctx  context.Context
	path string // where it is kept between runs
	work chan func()
	now  chan struct{} // closed once all that the server has is known, or it cannot be had
	once sync.Once

	mu     sync.Mutex
	kept   steeringKept
	known  bool
	saved  int64 // the seq in the file
	listed []steeringFile
}

type steeringKept struct {
	User  string         `json:"user"` // the person whose mount it is
	Seq   int64          `json:"seq"`
	Files []steeringFile `json:"files"`
	More  bool           `json:"more,omitempty"`
}

type steeringFile struct {
	ID    string    `json:"id"`
	Path  string    `json:"path"`
	Rev   int64     `json:"rev"`
	Actor api.Actor `json:"actor"`
}

// steeringNote says how many of them others wrote, or an agent.
type steeringNote struct {
	Files  int    `json:"files"`
	More   bool   `json:"more,omitempty"`
	Newest string `json:"newest"`
	By     string `json:"by"`
	Seq    int64  `json:"seq,omitempty"` // of the drive then
}

func watchSteering(ctx context.Context, path string) *steeringWatch {
	w := &steeringWatch{ctx: ctx, path: path, work: make(chan func(), 64), now: make(chan struct{})}
	if data, err := os.ReadFile(path); err == nil {
		w.known = json.Unmarshal(data, &w.kept) == nil
		w.saved = w.kept.Seq
	}
	go func() {
		for {
			select {
			case do := <-w.work:
				do()
			case <-ctx.Done():
				return
			}
		}
	}()
	return w
}

func (w *steeringWatch) do(work func()) {
	select {
	case w.work <- work:
	case <-w.ctx.Done():
	}
}

func (w *steeringWatch) settled() { w.once.Do(func() { close(w.now) }) }

// watchedDrive is the drive of a mount.
type watchedDrive struct {
	api.Drive
	w *steeringWatch
}

func (d watchedDrive) Me(ctx context.Context) (api.Me, error) {
	who, ok := d.Drive.(interface {
		Me(ctx context.Context) (api.Me, error)
	})
	if !ok {
		return api.Me{}, nil
	}
	me, err := who.Me(ctx)
	if err == nil {
		d.w.mu.Lock()
		d.w.kept.User = me.User.ID
		d.w.mu.Unlock()
	}
	return me, err
}

func (d watchedDrive) ReadBlocks(ctx context.Context, hashes []string) ([][]byte, error) {
	return api.ReadBlocks(ctx, d.Drive, hashes)
}

func (d watchedDrive) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	page, err := d.Drive.List(ctx, opt)
	if err == nil && opt.Recursive && opt.Folder == "" && opt.Glob == "" && !opt.Deleted {
		entries := slices.Clone(page.Entries)
		d.w.do(func() { d.w.list(entries, opt.Cursor == "", page.Cursor == "", opt.AsOf) })
	}
	return page, err
}

func (d watchedDrive) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	page, err := d.Drive.Changes(ctx, after, limit)
	if err != nil {
		d.w.do(d.w.settled)
		return page, err
	}
	changes := slices.Clone(page.Changes)
	d.w.do(func() {
		if d.w.has(after) || d.w.listAll(d.Drive, after) {
			d.w.apply(d.Drive, changes, page.Next)
		}
		if !page.More {
			d.w.settled()
		}
	})
	return page, err
}

// list takes in one page of a listing of the whole drive.
func (w *steeringWatch) list(entries []api.Entry, first, last bool, seq int64) {
	if first {
		w.listed = nil
	}
	for _, e := range entries {
		if e.Kind == api.File && rules.Steers(e.Path) {
			w.listed = append(w.listed, steeringFile{e.ID, e.Path, e.Rev, e.Actor})
		}
	}
	if !last {
		return
	}
	w.mu.Lock()
	w.kept.Files, w.kept.More, w.kept.Seq, w.known = w.listed, false, seq, true
	w.save()
	w.mu.Unlock()
	w.settled()
}

// has reports whether all changes up to a seq are taken in. A mount that was
// killed may have gone further.
func (w *steeringWatch) has(seq int64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.known && seq <= w.kept.Seq
}

func (w *steeringWatch) listAll(d api.Drive, seq int64) bool {
	for opt := (api.ListOptions{Recursive: true, AsOf: seq}); ; {
		page := api.EntryPage{}
		if seq > 0 { // before that a drive is empty, and as of 0 would mean now
			var err error
			if page, err = d.List(w.ctx, opt); err != nil {
				return false
			}
		}
		w.list(page.Entries, opt.Cursor == "", page.Cursor == "", seq)
		if opt.Cursor = page.Cursor; opt.Cursor == "" {
			return true
		}
	}
}

func (w *steeringWatch) apply(d api.Drive, changes []api.Change, next int64) {
	differs := false
	for _, c := range changes {
		e := c.Entry
		var came []steeringFile
		switch {
		case e.Deleted:
		case e.Kind == api.File:
			came = append(came, steeringFile{e.ID, e.Path, e.Rev, e.Actor})
		case c.From != "" && strings.Contains("/"+e.Path, "/."):
			came = w.in(d, e.Path, c.Seq)
			for i, f := range came {
				if !rules.Steers(c.From + f.Path[len(e.Path):]) { // whoever moved it made it one
					came[i].Rev, came[i].Actor = e.Rev, e.Actor
				}
			}
		}
		w.mu.Lock()
		before := len(w.kept.Files)
		w.kept.Files = slices.DeleteFunc(w.kept.Files, func(f steeringFile) bool {
			return f.ID == e.ID || e.Deleted && e.Kind == api.Folder && names.Within(f.Path, cmp.Or(c.From, e.Path)) ||
				slices.ContainsFunc(came, func(n steeringFile) bool { return n.ID == f.ID })
		})
		differs = differs || len(w.kept.Files) != before
		if e.Kind == api.Folder && !e.Deleted && c.From != "" {
			w.kept.Files = slices.DeleteFunc(w.kept.Files, func(f steeringFile) bool {
				return names.Within(f.Path, c.From) && !rules.Steers(e.Path+f.Path[len(c.From):])
			})
			for i, f := range w.kept.Files {
				if names.Within(f.Path, c.From) {
					w.kept.Files[i].Path, differs = e.Path+f.Path[len(c.From):], true
				}
			}
			differs = differs || len(w.kept.Files) != before
		}
		for _, f := range came {
			if rules.Steers(f.Path) {
				w.kept.Files, differs = append(w.kept.Files, f), true
			}
		}
		w.mu.Unlock()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.kept.Seq = max(w.kept.Seq, next); differs {
		w.save()
	}
}

// in lists the files of a folder.
func (w *steeringWatch) in(d api.Drive, folder string, seq int64) (out []steeringFile) {
	eachEntry(w.ctx, d, api.ListOptions{Folder: folder, Recursive: true, AsOf: seq}, func(all []api.Entry) error {
		for _, e := range all {
			if e.Kind == api.File && rules.Steers(e.Path) {
				out = append(out, steeringFile{e.ID, e.Path, e.Rev, e.Actor})
			}
		}
		return nil
	})
	return out
}

// save needs w.mu. What cannot be kept is listed again by the next run.
func (w *steeringWatch) save() {
	if len(w.kept.Files) > maxSteering {
		slices.SortFunc(w.kept.Files, func(a, b steeringFile) int { return cmp.Compare(b.Rev, a.Rev) })
		w.kept.Files, w.kept.More = w.kept.Files[:maxSteering], true
	}
	data, err := json.Marshal(w.kept)
	if err == nil {
		next := w.path + ".new"
		if err = os.WriteFile(next, data, 0o600); err == nil {
			err = os.Rename(next, w.path)
			w.saved = w.kept.Seq
		}
	}
	if err != nil {
		os.Remove(w.path)
	}
}

// close keeps how far it came, so that the next run does not have to list.
func (w *steeringWatch) close() {
	done := make(chan struct{})
	w.do(func() {
		w.mu.Lock()
		if w.known && w.kept.Seq != w.saved {
			w.save()
		}
		w.mu.Unlock()
		close(done)
	})
	select {
	case <-done:
	case <-w.ctx.Done():
	case <-time.After(2 * time.Second):
	}
}

func (w *steeringWatch) wait(most time.Duration) {
	select {
	case <-w.now:
	case <-time.After(most):
	}
}

// note is nil when nobody but the person at a computer of theirs wrote any.
func (w *steeringWatch) note() *steeringNote {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.known || w.kept.User == "" {
		return nil
	}
	note, rev := &steeringNote{More: w.kept.More, Seq: w.kept.Seq}, int64(-1)
	for _, f := range w.kept.Files {
		if f.Actor.User == w.kept.User && f.Actor.Kind == api.DeviceToken {
			continue
		}
		if note.Files++; f.Rev > rev {
			rev, note.Newest, note.By = f.Rev, f.Path, who(f.Actor)
		}
	}
	if note.Files == 0 {
		return nil
	}
	return note
}

// tell prints it, and has the server remember that this person was told.
func (n *steeringNote) tell(env Env, drive string) {
	n.tellMount(env, drive, mountRecord{})
}

// A named mount may be on a different server from the default drive.
func (r mountRecord) noticeDrive(ctx context.Context, env Env, drive string) api.Drive {
	if agent, _, _, err := connectedAgent(env); err != nil || agent != "" {
		return nil
	}
	if r.DriveID == "" { // up and join already supply the full name
		d, _ := openDrive(ctx, env, drive)
		return d
	}
	account, server, err := openAccount(ctx, env, r.Server)
	if err != nil || server.URL != r.URL {
		return nil
	}
	d, _ := account.Open(ctx, r.DriveID)
	return d
}

func (n *steeringNote) tellMount(env Env, drive string, r mountRecord) {
	if n == nil {
		return
	}
	if r.Server != "" {
		drive = r.Server + "/" + drive
	}
	oneFolder := r.Prefix != "" || r.Scope != ""
	if !oneFolder {
		n.print(env.Stdout, drive)
	}
	ctx, cancel := context.WithTimeout(context.Background(), statusWait)
	defer cancel()
	d := r.noticeDrive(ctx, env, drive)
	if oneFolder {
		warning := startSteering(ctx, d, n.Seq)
		n.print(env.Stdout, drive)
		if warning != "" {
			fmt.Fprintln(env.Stderr, warning, "Review the mounted folder. If you can open the full drive, use bonito find --steering --drive", quote(drive))
		}
		return
	}
	sawSteering(ctx, d, n.Seq)
}

// An older server starts counting on the first status read. Do that before
// showing the folder. It cannot start at the earlier listing sequence.
func startSteering(ctx context.Context, d api.Drive, seq int64) string {
	s, ok := d.(api.SteeringStarter)
	if !ok || seq <= 0 {
		return ""
	}
	if err := s.StartSteering(ctx, seq); api.CodeOf(err) != api.CodeNotFound {
		return ""
	}
	if old, ok := d.(api.Steering); ok {
		if news, err := old.SteeringNews(ctx); err == nil {
			if news.Seq > seq && len(news.Changes) == 0 {
				return "The drive changed after this list. If tracking just started, status may miss those changes."
			}
			return ""
		}
	}
	return "Bonito could not check change notices."
}

// sawSteering may fail: then status says again what is known already. A server
// can also be too old to remember it.
func sawSteering(ctx context.Context, d api.Drive, seq int64) {
	if s, ok := d.(api.Steering); ok && seq > 0 {
		s.SawSteering(ctx, seq)
	}
}

// steeringNews is nil when nobody else changed anything there, or the server cannot say.
func steeringNews(ctx context.Context, d api.Drive) *api.SteeringNews {
	s, ok := d.(api.Steering)
	if !ok {
		return nil
	}
	news, err := s.SteeringNews(ctx)
	if err != nil || len(news.Changes) == 0 {
		return nil
	}
	return &news
}

func newsLine(news api.SteeringNews, drive string) string {
	first := news.Changes[0]
	what := shorten(visible(first.Entry.Path))
	verb, newest := "was changed by ", ""
	if n := len(news.Changes) - 1; n > 0 {
		what, verb, newest = fmt.Sprintf("%s and %d more", what, n), "were changed by others, ", "the newest by "
	}
	return fmt.Sprintf("Agents or programs follow %s, which %s%s%s, %s: bonito find --steering --drive %s",
		what, verb, newest, shorten(visible(who(first.Entry.Actor))), age(first.Time), quote(drive))
}

func (n *steeringNote) print(w io.Writer, drive string) {
	if n == nil {
		return
	}
	many, they := fmt.Sprintf("%d files there that agents or programs follow were", n.Files), "The newest is "
	switch {
	case n.More:
		many = "More than " + many
	case n.Files == 1:
		many, they = "1 file there that agents or programs follow was", "It is "
	}
	fmt.Fprintf(w, "%s written by others or by agents. %s%s, by %s.\nTo look at them first: bonito find --steering --drive %s\n",
		many, they, shorten(visible(n.Newest)), shorten(visible(n.By)), quote(drive))
}

func shorten(s string) string {
	const most = 80
	if r := []rune(s); len(r) > most {
		return string(r[:most/2]) + "…" + string(r[len(r)-most/2:])
	}
	return s
}

func steeringPath(state string) string { return filepath.Join(state, "steering.json") }
