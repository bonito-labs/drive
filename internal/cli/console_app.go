package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
	"github.com/bonito-labs/drive/internal/mount"
	"github.com/bonito-labs/drive/internal/mount/vfs"
	"github.com/bonito-labs/drive/internal/names"
)

func init() {
	register(Command{Name: "app", Summary: "Keep the Mac app up to date", Hidden: true, Run: appHelper})
}

// How often the app hears about mounts, which are asked on this computer, and
// about servers.
const (
	appMounts  = time.Second
	appServers = 10 * time.Second
	appBatch   = 100
)

// appRequest is one line from the app.
type appRequest struct {
	ID      int64    `json:"id"`
	Refresh bool     `json:"refresh,omitempty"`
	Drive   string   `json:"drive,omitempty"` // server/drive to put files in
	Add     []string `json:"add,omitempty"`   // files and folders of this computer
}

// appReply is one line to the app. Status comes whenever it is another one.
type appReply struct {
	ID     int64      `json:"id,omitempty"`
	Status *appStatus `json:"status,omitempty"`
	Sent   int        `json:"sent,omitempty"`
	Total  int        `json:"total,omitempty"`
	Added  *appAdded  `json:"added,omitempty"`
	Error  string     `json:"error,omitempty"`
}

type appAdded struct {
	Files   int    `json:"files"`
	Skipped int    `json:"skipped,omitempty"` // what never goes into a drive, such as .git
	Path    string `json:"path,omitempty"`    // of the first one, in the drive
	Failed  int    `json:"failed,omitempty"`
	Why     string `json:"why,omitempty"` // about the first one that failed
}

type appStatus struct {
	Version      string      `json:"version"` // of this program
	Running      *runningApp `json:"running,omitempty"`
	Default      string      `json:"default,omitempty"` // server/drive
	Servers      []appServer `json:"servers"`
	Mounts       []appMount  `json:"mounts"`
	MountsUnread bool        `json:"mounts_unread,omitempty"`
}

type runningApp struct {
	URL     string `json:"url"`
	Version string `json:"version"`
	Shared  bool   `json:"shared"`
	Notice  string `json:"notice,omitempty"` // what is wrong with the storage that several computers share
}

type appServer struct {
	Name   string     `json:"name"`
	URL    string     `json:"url"`
	Local  bool       `json:"local"`
	Code   api.Code   `json:"code,omitempty"`
	Error  string     `json:"error,omitempty"`
	Drives []appDrive `json:"drives"`
}

type appDrive struct {
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	Write bool       `json:"write"`
	Holds []api.Hold `json:"holds,omitempty"`
}

type appMount struct {
	Server  string      `json:"server"`
	Drive   string      `json:"drive"`
	DriveID string      `json:"drive_id"`
	Folder  string      `json:"folder"`
	On      bool        `json:"on"`
	Stopped bool        `json:"stopped,omitempty"` // it ended without being asked to
	Unsent  int         `json:"unsent,omitempty"`
	Status  *vfs.Status `json:"status,omitempty"`
	retry   bool        // check the journal again on the next tick
}

// appHelper talks to the Mac app in lines of JSON until the app closes its end.
func appHelper(ctx context.Context, env Env, args []string) error {
	fs := flags("app")
	data := fs.String("data", "", "`FOLDER` of the server (default: the Bonito folder of this computer)")
	if _, ok, err := parse(env, fs, args, "app", 0); !ok {
		return err
	}
	dir, err := dataFolder(env, *data)
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	h := &helper{env: env, dir: dir, out: json.NewEncoder(env.Stdout), refresh: make(chan struct{}, 1), quit: stop}
	var work sync.WaitGroup
	defer work.Wait()
	defer stop()
	work.Go(func() { h.watch(ctx) })
	lines := bufio.NewScanner(env.Stdin)
	lines.Buffer(nil, 4<<20)
	for lines.Scan() {
		var req appRequest
		if err := json.Unmarshal(lines.Bytes(), &req); err != nil {
			return errors.New("This command is for the Mac app. Use bonito status.")
		}
		if req.Refresh {
			select {
			case h.refresh <- struct{}{}:
			default:
			}
		}
		if len(req.Add) > 0 {
			work.Go(func() { h.add(ctx, req) })
		}
	}
	return lines.Err()
}

type helper struct {
	env     Env
	dir     string
	refresh chan struct{}
	quit    func()

	mu  sync.Mutex
	out *json.Encoder
}

func (h *helper) say(r appReply) {
	h.mu.Lock()
	defer h.mu.Unlock()
	// Without the app there is nobody to work for.
	if h.out.Encode(r) != nil {
		h.quit()
	}
}

func (h *helper) watch(ctx context.Context) {
	var last []byte
	now := appStatus{Version: Version}
	tick := time.NewTicker(appMounts)
	defer tick.Stop()
	var due time.Time
	for ctx.Err() == nil {
		c, err := config.Load(h.env.Getenv)
		if err != nil {
			h.say(appReply{Error: message(err)})
			return
		}
		run, on := running(ctx, h.dir)
		full := !time.Now().Before(due) || on != (now.Running != nil)
		if full {
			now.Default, now.Servers = c.Default, lookAtServers(ctx, h.env, c)
			due = time.Now().Add(appServers)
		}
		if on {
			before := cmp.Or(now.Running, &runningApp{})
			now.Running = &runningApp{URL: run.URL, Version: run.Version, Shared: before.Shared, Notice: before.Notice}
			if i := slices.IndexFunc(c.Servers, func(s config.Server) bool { return s.URL == run.URL }); full && i >= 0 {
				if state, err := serverShare(ctx, c.Servers[i], nil); err == nil {
					now.Running.Shared = state.Share
				}
				asking, cancel := context.WithTimeout(ctx, statusWait)
				if me, err := dial(c.Servers[i], "").Me(asking); err == nil {
					now.Running.Notice = me.Server.Notice
				}
				cancel()
			}
		} else {
			now.Running = nil
		}
		now.Mounts, now.MountsUnread = mountsNow(ctx, c.Dir(), now.Mounts, full)
		if ctx.Err() != nil {
			return
		}
		if data, err := json.Marshal(steady(now)); err == nil && !bytes.Equal(data, last) {
			last = data
			sent := now
			h.say(appReply{Status: &sent})
		}
		select {
		case <-ctx.Done():
		case <-h.refresh:
			due = time.Time{}
		case <-tick.C:
		}
	}
}

// steady leaves out what changes all the time and says nothing new.
func steady(s appStatus) appStatus {
	s.Mounts = slices.Clone(s.Mounts)
	for i, m := range s.Mounts {
		if m.Status != nil {
			status := *m.Status
			status.Seq, status.Cached, status.Files = 0, 0, 0
			s.Mounts[i].Status = &status
		}
	}
	return s
}

func lookAtServers(ctx context.Context, env Env, c *config.Config) []appServer {
	out := make([]appServer, len(c.Servers))
	var all sync.WaitGroup
	for i, s := range c.Servers {
		all.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, statusWait)
			defer cancel()
			seen := appServer{Name: s.Name, URL: s.URL, Local: onThisComputer(s.URL), Drives: []appDrive{}}
			if err := seen.look(ctx, env, s); err != nil {
				seen.Code, seen.Error = api.CodeOf(err), message(err)
				if ctx.Err() != nil {
					seen.Code, seen.Error = api.CodeUnavailable, "It did not answer in time."
				}
			}
			out[i] = seen
		})
	}
	all.Wait()
	return out
}

func (seen *appServer) look(ctx context.Context, env Env, s config.Server) error {
	account := dial(s, "")
	drives, err := account.Drives(ctx)
	if err != nil {
		return err
	}
	for _, info := range drives {
		d, err := account.Open(ctx, info.ID)
		if err != nil {
			return err
		}
		drive := appDrive{ID: info.ID, Name: info.Name, Write: info.Write}
		if info.Write {
			if drive.Holds, err = d.Holds(ctx); err != nil {
				return err
			}
		}
		seen.Drives = append(seen.Drives, drive)
	}
	return nil
}

// mountsNow asks the mounts that run. What the others left unsent is read from
// disk only now and then.
func mountsNow(ctx context.Context, dir string, before []appMount, full bool) ([]appMount, bool) {
	out := []appMount{}
	records, unread := scanMounts(dir)
	for _, r := range records {
		if r.who() != "" {
			continue
		}
		if r.DriveID == "" || r.Folder == "" {
			unread = true
			continue
		}
		// An interrupted Mac mount can have no journaled changes at all.
		// The menu must not confirm that everything was saved in that case.
		s, on := r.live(ctx)
		files := filepath.Join(r.state, "files")
		if ids, err := mount.Interrupted(files); err != nil || len(ids) > 0 {
			unread = true
		}
		m := appMount{Server: r.Server, Drive: r.Drive, DriveID: r.DriveID, Folder: r.Folder}
		if on {
			m.On, m.Status, m.Unsent, m.Drive = true, &s.Status, s.Status.Unsent, cmp.Or(s.Status.Drive, r.Drive)
			out = append(out, m)
			continue
		}
		m.Stopped = r.Address != ""
		i := slices.IndexFunc(before, func(b appMount) bool {
			return b.Server == r.Server && b.DriveID == r.DriveID && b.Folder == r.Folder
		})
		if i >= 0 {
			m.Unsent = before[i].Unsent
		}
		if full || i < 0 || before[i].On || before[i].retry || before[i].Stopped != m.Stopped {
			waiting, err := vfs.Waiting(files)
			if err == nil {
				m.Unsent = len(waiting)
			} else {
				m.Stopped = m.Stopped || errors.Is(err, vfs.ErrBusy)
				m.retry, unread = true, true
			}
		}
		out = append(out, m)
	}
	return out, unread
}

// add puts files of this computer at the top of a drive. Nothing there is
// replaced: a name that is taken gets a number.
func (h *helper) add(ctx context.Context, req appRequest) {
	added, err := h.addFiles(ctx, req)
	if err != nil {
		h.say(appReply{ID: req.ID, Error: clean(message(err))})
		return
	}
	h.say(appReply{ID: req.ID, Added: &added})
}

func (h *helper) addFiles(ctx context.Context, req appRequest) (added appAdded, err error) {
	d, err := OpenDrive(ctx, h.env, req.Drive)
	if err != nil {
		return added, err
	}
	taken := map[string]bool{}
	if err := eachEntry(ctx, d, api.ListOptions{}, func(entries []api.Entry) error {
		for _, e := range entries {
			taken[names.Fold(e.Name)] = true
		}
		return nil
	}); err != nil {
		return added, err
	}
	var all []upload
	for _, local := range req.Add {
		base := filepath.Base(local)
		if names.Local(base) {
			added.Skipped++
			continue
		}
		name := freeFile(base, taken)
		taken[names.Fold(name)] = true
		all = append(all, added.plan(ctx, local, name)...)
	}
	call := &fileCall{env: h.env}
	for part := range slices.Chunk(all, appBatch) {
		h.say(appReply{ID: req.ID, Sent: added.Files, Total: len(all)})
		var ops []api.Op
		for _, u := range part {
			content, err := call.send(ctx, d, u.local)
			if local := (*fs.PathError)(nil); errors.As(err, &local) || errors.Is(err, io.ErrUnexpectedEOF) {
				added.fail(u.local, err)
				continue
			}
			if err != nil {
				return added, partly(added.Files, about(u.remote, err))
			}
			ops = append(ops, api.Op{Kind: api.OpPut, Path: u.remote, Content: content, Exec: u.exec, ModTime: u.modTime, OnConflict: api.Copy})
		}
		if len(ops) == 0 {
			continue
		}
		done, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: ops})
		if err != nil {
			return added, partly(added.Files, err)
		}
		if added.Files == 0 {
			added.Path = done.Results[0].Entry.Path
		}
		added.Files += len(ops)
	}
	return added, nil
}

// plan lists the files of a dropped file or folder. One that cannot be read or
// kept does not hold back the others.
func (a *appAdded) plan(ctx context.Context, local, name string) (all []upload) {
	root, err := filepath.EvalSymlinks(local)
	if err != nil {
		a.fail(local, err)
		return nil
	}
	filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		rel, relErr := filepath.Rel(root, file)
		if err = errors.Join(err, relErr); err != nil {
			a.fail(file, err)
			return nil
		}
		remote := name
		if rel != "." {
			// macOS keeps the picture of a folder in a file of this name.
			if names.Local(filepath.ToSlash(rel)) || entry.Name() == "Icon\r" {
				a.Skipped++
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			remote = name + "/" + filepath.ToSlash(rel)
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			a.Skipped++
			return nil
		}
		info, err := entry.Info()
		if err == nil {
			remote, err = names.Clean(remote)
		}
		if err != nil {
			a.fail(file, err)
			return nil
		}
		all = append(all, localUpload(file, remote, info))
		return nil
	})
	return all
}

func (a *appAdded) fail(local string, err error) {
	if a.Failed++; a.Failed > 1 {
		return
	}
	if path := (*fs.PathError)(nil); errors.As(err, &path) {
		err = path.Err
	}
	switch {
	case errors.Is(err, fs.ErrPermission):
		a.Why = "You may not read it."
	case errors.Is(err, fs.ErrNotExist):
		a.Why = "It is not there any more."
	case errors.Is(err, io.ErrUnexpectedEOF):
		a.Why = "It changed at that moment."
	default:
		a.Why = message(err)
	}
	a.Why = clean(filepath.Base(local) + ": " + a.Why)
}

func partly(files int, err error) error {
	if files == 0 {
		return err
	}
	return fmt.Errorf("%d files were added before this: %w", files, err)
}

// freeFile is name, or "name 2.ext" and so on when that is taken.
func freeFile(name string, taken map[string]bool) string {
	ext := path.Ext(name)
	if ext == name {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	for n := 2; taken[names.Fold(name)]; n++ {
		name = fmt.Sprintf("%s %d%s", stem, n, ext)
	}
	return name
}
