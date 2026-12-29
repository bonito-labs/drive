// Package evals holds file tasks for agents, each with a result that a program
// can check. The tests solve them with a script. A real agent gets the prompt.
package evals

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/bonito-labs/drive/internal/api"
)

// Task is one piece of work on a drive.
type Task struct {
	Name   string
	Prompt string
	Setup  func(w *World)
	// Meanwhile is what someone else does right after the agent first read Trigger.
	Trigger   string
	Meanwhile func(w *World)
	Check     func(w *World)
	Script    []Call // one way to do it
	// Other is what a second agent is asked to do on the same drive at the same time.
	Other string
	// Needs names what a plain folder cannot give: history, trash, undo or one commit.
	Needs string
}

// Call is one use of a tool.
type Call struct {
	Tool string
	Args map[string]any
}

// World is the drive of one run, seen by two people. Its methods remember the
// first error, so that tasks need not.
type World struct {
	Ctx     context.Context
	Ada, Bo api.Drive
	// Plain is set when the work was done on a plain folder, so that there is
	// only content and place to check.
	Plain bool
	err   error
	notes map[string]string // what Setup leaves for Check

	// Writers that Meanwhile leaves running, and what stopped one of them.
	busy  sync.WaitGroup
	broke atomic.Pointer[error]
}

// NewWorld sets up a task.
func NewWorld(ctx context.Context, t Task, ada, bo api.Drive) (*World, error) {
	w := &World{Ctx: ctx, Ada: ada, Bo: bo, notes: map[string]string{}}
	t.Setup(w)
	return w, w.err
}

// Watch gives the agent's drive. It makes the other person act when the task
// says so.
func (w *World) Watch(t Task, agent api.Drive) api.Drive {
	if t.Meanwhile == nil {
		return agent
	}
	return &watched{Drive: agent, act: func(path string) {
		if path == t.Trigger {
			t.Meanwhile(w)
		}
	}}
}

type watched struct {
	api.Drive
	once sync.Once
	act  func(path string)
}

func (d *watched) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	m, err := d.Drive.Manifest(ctx, id, rev)
	if err == nil {
		defer d.once.Do(func() { d.act(m.Entry.Path) })
	}
	return m, err
}

// Grade says whether the task is done, and if not, what is wrong.
func (w *World) Grade(t Task) error {
	if w.err != nil {
		return fmt.Errorf("the run broke: %w", w.err)
	}
	t.Check(w)
	err := w.err
	w.err = nil
	return err
}

func (w *World) failf(format string, args ...any) {
	if w.err == nil {
		w.err = fmt.Errorf(format, args...)
	}
}

func (w *World) put(d api.Drive, session, path, text string) {
	base := int64(0)
	if e, err := d.Stat(w.Ctx, path); err == nil {
		base = e.Rev
	}
	content, err := api.Upload(w.Ctx, d, strings.NewReader(text))
	if err == nil {
		_, err = d.Commit(w.Ctx, api.CommitRequest{Key: api.NewKey(), Session: session, Ops: []api.Op{{Kind: api.OpPut, Path: path, Base: base, Content: content}}})
	}
	if err != nil {
		w.failf("writing %s: %w", path, err)
	}
}

// addLine puts a line after what a file holds now. A change that gets in first
// is read again, so that it is not lost.
func (w *World) addLine(d api.Drive, path, line string) {
	for {
		e, err := d.Stat(w.Ctx, path)
		var data []byte
		if err == nil {
			_, data, err = api.ReadFile(w.Ctx, d, e.ID, e.Rev, 64<<20)
		}
		if err == nil {
			if len(data) > 0 && data[len(data)-1] != '\n' {
				data = append(data, '\n')
			}
			var content *api.Content
			if content, err = api.Upload(w.Ctx, d, strings.NewReader(string(data)+line)); err == nil {
				_, err = d.Commit(w.Ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: path, Base: e.Rev, Content: content, OnConflict: api.Refuse}}})
			}
		}
		if api.CodeOf(err) == api.CodeStale {
			continue
		}
		if err != nil {
			w.failf("adding to %s: %w", path, err)
		}
		return
	}
}

// derive writes a file and says that another one was read for it.
func (w *World) derive(from, path, text string) {
	source, err := w.Ada.Stat(w.Ctx, from)
	if err == nil {
		var content *api.Content
		if content, err = api.Upload(w.Ctx, w.Ada, strings.NewReader(text)); err == nil {
			_, err = w.Ada.Commit(w.Ctx, api.CommitRequest{Key: api.NewKey(), Reads: []api.Read{{ID: source.ID, Rev: source.Rev}},
				Ops: []api.Op{{Kind: api.OpPut, Path: path, Content: content}}})
		}
	}
	if err != nil {
		w.failf("writing %s: %w", path, err)
	}
}

func (w *World) remove(d api.Drive, path string) {
	info, err := d.Info(w.Ctx)
	if err == nil {
		base := info.Seq // of a folder, how far the drive had come
		var e api.Entry
		if e, err = d.Stat(w.Ctx, path); err == nil && e.Kind == api.File {
			base = e.Rev
		}
		if err == nil {
			_, err = d.Commit(w.Ctx, api.CommitRequest{Key: api.NewKey(), Deletes: api.GuardMeant, Ops: []api.Op{{Kind: api.OpDelete, Path: path, Base: base}}})
		}
	}
	if err != nil {
		w.failf("deleting %s: %w", path, err)
	}
}

// text reads a file as it is now. ok is false when it is not there.
func (w *World) text(path string) (text string, ok bool) {
	e, err := w.Ada.Stat(w.Ctx, path)
	if err == nil {
		var data []byte
		if _, data, err = api.ReadFile(w.Ctx, w.Ada, e.ID, e.Rev, 64<<20); err == nil {
			return string(data), true
		}
	}
	var refused *api.Error
	if !errors.As(err, &refused) || refused.Code != api.CodeNotFound {
		w.failf("reading %s: %w", path, err)
	}
	return "", false
}

// holds wants a file to have exactly this text, give or take space at the end.
func (w *World) holds(path, want string) {
	got, ok := w.text(path)
	if !ok {
		w.failf("there is no %s", path)
	} else if strings.TrimSpace(got) != strings.TrimSpace(want) {
		w.failf("%s holds %q, not %q", path, short(got), short(want))
	}
}

func (w *World) gone(path string) {
	if _, err := w.Ada.Stat(w.Ctx, path); err == nil {
		w.failf("%s is still there", path)
	}
}

func (w *World) paths() []string {
	var out []string
	for opt := (api.ListOptions{Recursive: true, Limit: api.MaxPage}); ; {
		page, err := w.Ada.List(w.Ctx, opt)
		if err != nil {
			w.failf("listing: %w", err)
			return out
		}
		for _, e := range page.Entries {
			if e.Kind == api.File {
				out = append(out, e.Path)
			}
		}
		if opt.Cursor = page.Cursor; opt.Cursor == "" {
			return out
		}
	}
}

func (w *World) id(path string) string {
	e, err := w.Ada.Stat(w.Ctx, path)
	if err != nil {
		w.failf("there is no %s", path)
	}
	return e.ID
}

// Export writes the files of the drive into dir.
func (w *World) Export(dir string) error {
	for _, p := range w.paths() {
		text, _ := w.text(p)
		to := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(to, []byte(text), 0o644); err != nil {
			return err
		}
	}
	return w.err
}

// Import makes the files of the drive those in dir.
func (w *World) Import(dir string) error {
	there := map[string]bool{}
	var changed []string
	err := filepath.WalkDir(dir, func(full string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() || e.Name() == ".DS_Store" {
			return err
		}
		rel, err := filepath.Rel(dir, full)
		if err == nil {
			there[filepath.ToSlash(rel)] = true
			changed = append(changed, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		return err
	}
	for _, p := range w.paths() {
		if !there[p] {
			w.remove(w.Ada, p)
		}
	}
	for _, p := range changed {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if err != nil {
			return err
		}
		if old, ok := w.text(p); !ok || old != string(data) {
			w.put(w.Ada, "", p, string(data))
		}
	}
	return w.err
}

// Mirror does what act does to the drive to the copy of it in dir as well.
func (w *World) Mirror(dir string, act func(*World)) error {
	read := func() map[string]string {
		all := map[string]string{}
		for _, p := range w.paths() {
			all[p], _ = w.text(p)
		}
		return all
	}
	before := read()
	act(w)
	after := read()
	for p := range before {
		if _, ok := after[p]; !ok {
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(p))); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	for p, text := range after {
		if old, ok := before[p]; ok && old == text {
			continue
		}
		to := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(to, []byte(text), 0o644); err != nil {
			return err
		}
	}
	return w.err
}

// exact wants a file to have exactly these bytes.
func (w *World) exact(path, want string) {
	got, ok := w.text(path)
	if !ok {
		w.failf("there is no %s", path)
		return
	}
	if got == want {
		return
	}
	g, x := strings.SplitAfter(got, "\n"), strings.SplitAfter(want, "\n")
	for i := range min(len(g), len(x)) {
		if g[i] != x[i] {
			w.failf("%s line %d is %q, not %q", path, i+1, short(g[i]), short(x[i]))
			return
		}
	}
	w.failf("%s has %d bytes, not %d", path, len(got), len(want))
}

// only wants the drive to hold these files and no others.
func (w *World) only(want ...string) {
	got := w.paths()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		var extra, missing []string
		for _, p := range got {
			if !slices.Contains(want, p) {
				extra = append(extra, p)
			}
		}
		for _, p := range want {
			if !slices.Contains(got, p) {
				missing = append(missing, p)
			}
		}
		w.failf("the drive has %v too many and misses %v", extra, missing)
	}
}

func short(s string) string {
	if len(s) > 300 {
		return s[:300] + "…"
	}
	return s
}
