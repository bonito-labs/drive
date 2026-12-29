package chaos

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/names"
)

// Folder is a drive as a folder on one computer, by a mount or by folder sync.
type Folder interface {
	Dir() string
	// Kill ends what keeps the folder up to date with SIGKILL and starts it again.
	Kill() error
	// Cut takes the computer off the network until Heal.
	Cut()
	Heal()
}

// FolderReport says where every saved line ended up.
type FolderReport struct {
	Violations []string
	Saves      int
	Failed     int // saves that returned an error, which promise nothing
	Saved      int // lines whose save returned without an error
	Current    int
	Copies     int // only in conflict copies
	Removed    int // taken out by someone who had read them, or in a deleted file
	AtRisk     int // closed without fsync just before a kill, and gone
	Slowest    time.Duration
	Errors     map[string]int // why saves failed
	Trace      []string       // what the people did, with times
}

func (r *FolderReport) String() string {
	return fmt.Sprintf("%d saves, %d failed. %d saved lines: %d current, %d in conflict copies, %d removed on purpose, %d not synced before a kill. "+
		"All folders agreed after %s. %d violations.", r.Saves, r.Failed, r.Saved, r.Current, r.Copies, r.Removed, r.AtRisk, r.Slowest.Round(time.Millisecond), len(r.Violations))
}

type savedLine struct {
	who, file, how string
	synced         bool
	at             time.Time
}

type desk struct {
	id     int
	folder Folder
	mu     sync.RWMutex // held for writing while the folder is being killed
	rng    *rand.Rand
	count  int
	kills  []time.Time
}

type ledger struct {
	mu      sync.Mutex
	saved   map[string]savedLine
	removed map[string]bool // lines someone took out after reading them
	deleted []deletion
	saves   int
	failed  int
	errs    map[string]int
	trace   []string
}

type deletion struct {
	who, file string
	at        time.Time
}

var folderFiles = []string{"notes.md", "team/plan.md", "team/log.txt", "a/b/deep.md"}

// Folders lets several people save files through their own folders while these
// are killed and cut off, waits until all agree, and accounts for every line.
// d must see the whole drive.
func Folders(ctx context.Context, folders []Folder, d api.Drive, p Plan) (*FolderReport, error) {
	l := &ledger{saved: map[string]savedLine{}, removed: map[string]bool{}, errs: map[string]int{}}
	run, stop := context.WithTimeout(ctx, p.Duration)
	defer stop()
	var wg sync.WaitGroup
	var desks []*desk
	broken := make([]error, len(folders))
	for i, f := range folders {
		w := &desk{id: i, folder: f, rng: rand.New(rand.NewPCG(p.Seed, uint64(100+i)))}
		desks = append(desks, w)
		wg.Go(func() {
			for run.Err() == nil {
				w.mu.RLock()
				w.work(l)
				w.mu.RUnlock()
				pause(run, time.Duration(20+w.rng.IntN(300))*time.Millisecond)
			}
		})
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(p.Seed, uint64(200+i)))
			for {
				pause(run, time.Duration(2000+rng.IntN(8000))*time.Millisecond)
				if run.Err() != nil {
					return
				}
				if rng.IntN(2) == 0 {
					hold := time.Duration(200+rng.IntN(5000)) * time.Millisecond
					l.mu.Lock()
					l.note("p%d is off the network for %s", i, hold)
					l.mu.Unlock()
					f.Cut()
					pause(run, hold)
					f.Heal()
					continue
				}
				w.mu.Lock()
				w.kills = append(w.kills, time.Now())
				err := f.Kill()
				w.mu.Unlock()
				l.mu.Lock()
				l.note("p%d was killed and is back", i)
				l.mu.Unlock()
				if err != nil {
					broken[i] = fmt.Errorf("folder %d did not come back: %w", i, err)
					stop()
					return
				}
			}
		})
	}
	wg.Wait()
	for _, f := range folders {
		f.Heal()
	}
	if err := errors.Join(broken...); err != nil {
		return nil, err
	}
	report := &FolderReport{Trace: l.trace, Saves: l.saves, Failed: l.failed, Saved: len(l.saved), Errors: l.errs}
	for text, n := range l.errs {
		if n > l.saves/4 {
			report.Violations = append(report.Violations, fmt.Sprintf("%d of %d saves failed: %s", n, l.saves, text))
		}
	}
	began := time.Now()
	if err := agree(ctx, folders, d); err != nil {
		report.Violations = append(report.Violations, err.Error())
	}
	report.Slowest = time.Since(began)
	return report, account(ctx, d, l, desks, report)
}

// work is one thing a person does: open a file and save it changed, or move or delete one.
func (w *desk) work(l *ledger) {
	name := folderFiles[w.rng.IntN(len(folderFiles))]
	p := filepath.Join(w.folder.Dir(), filepath.FromSlash(name))
	switch roll := w.rng.IntN(100); {
	case roll < 3:
		data, err := os.ReadFile(p)
		if err != nil || os.Remove(p) != nil {
			return
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		for line := range lines(data) {
			l.removed[line] = true
		}
		l.deleted = append(l.deleted, deletion{fmt.Sprintf("p%d", w.id), name, time.Now()})
		l.note("p%d deletes %s", w.id, name)
		return
	case roll < 6:
		to := folderFiles[w.rng.IntN(len(folderFiles))]
		if _, err := os.Lstat(filepath.Join(w.folder.Dir(), filepath.FromSlash(to))); errors.Is(err, fs.ErrNotExist) {
			if os.Rename(p, filepath.Join(w.folder.Dir(), filepath.FromSlash(to))) == nil {
				l.mu.Lock()
				l.note("p%d moves %s to %s", w.id, name, to)
				l.mu.Unlock()
			}
		}
		return
	}
	w.count++
	line := fmt.Sprintf("p%d line %d", w.id, w.count)
	s := savedLine{who: fmt.Sprintf("p%d", w.id), file: name, synced: w.rng.IntN(2) == 0}
	var gone []string
	var err error
	if err = os.MkdirAll(filepath.Dir(p), 0o755); err == nil {
		switch w.rng.IntN(4) {
		case 0:
			s.how = "append"
			err = write(p, []byte(line+"\n"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, s.synced)
		case 1:
			s.how = "save in place"
			var body []byte
			if body, gone, err = w.change(p, line); err == nil {
				err = write(p, body, os.O_TRUNC|os.O_CREATE|os.O_WRONLY, s.synced)
			}
		default:
			s.how = "save by rename"
			var body []byte
			if body, gone, err = w.change(p, line); err == nil {
				tmp := filepath.Join(filepath.Dir(p), fmt.Sprintf(".%s.%d.tmp", filepath.Base(p), w.id))
				if err = write(tmp, body, os.O_TRUNC|os.O_CREATE|os.O_WRONLY, s.synced); err == nil {
					err = os.Rename(tmp, p)
				}
			}
		}
	}
	s.at = time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.saves++
	// Even a save that failed may have taken effect.
	for _, g := range gone {
		l.removed[g] = true
	}
	if err != nil {
		l.failed++
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = fmt.Errorf("%s: %w", pathErr.Op, pathErr.Err)
		}
		l.errs[err.Error()]++
		return
	}
	l.saved[line] = s
	l.note("%s: %s, fsync %v, took out %d", line, s.how+" "+name, s.synced, len(gone))
}

func (l *ledger) note(format string, args ...any) {
	l.trace = append(l.trace, time.Now().Format("15:04:05.000 ")+fmt.Sprintf(format, args...))
}

// change reads a file as an editor does, thinks for a moment, and returns it
// with one line more and sometimes one line less.
func (w *desk) change(p, line string) (body []byte, gone []string, err error) {
	data, err := os.ReadFile(p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
	}
	var all []string
	if len(data) > 0 {
		all = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	time.Sleep(time.Duration(w.rng.IntN(200)) * time.Millisecond)
	if len(all) > 40 {
		gone, all = slices.Clone(all[:20]), slices.Clone(all[20:])
	} else if len(all) > 4 && w.rng.IntN(5) == 0 {
		i := w.rng.IntN(len(all))
		gone = []string{all[i]}
		all = slices.Delete(all, i, i+1)
	}
	all = slices.Insert(all, w.rng.IntN(len(all)+1), line)
	return text(all), gone, nil
}

func write(p string, data []byte, flags int, sync bool) error {
	f, err := os.OpenFile(p, flags, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil && sync {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func readFolder(dir string) (map[string][]byte, error) {
	all := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if rel = filepath.ToSlash(rel); names.Local(rel) {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if e.IsDir() {
			return nil
		}
		all[rel], err = os.ReadFile(p)
		return err
	})
	return all, err
}

func readDrive(ctx context.Context, d api.Drive) (map[string][]byte, error) {
	entries, err := list(ctx, d, api.ListOptions{Recursive: true})
	if err != nil {
		return nil, err
	}
	all := map[string][]byte{}
	for _, e := range entries {
		if e.Kind == api.File {
			if all[e.Path], err = apitest.ReadAll(ctx, d, e.ID, e.Rev); err != nil {
				return nil, err
			}
		}
	}
	return all, nil
}

// agree waits until every folder shows exactly what the drive holds, twice in a row.
func agree(ctx context.Context, folders []Folder, d api.Drive) error {
	var why []string
	calm := 0
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); pause(ctx, 500*time.Millisecond) {
		if err := ctx.Err(); err != nil {
			return err
		}
		before, err := d.Info(ctx)
		if err != nil {
			return err
		}
		want, err := readDrive(ctx, d)
		if err != nil {
			why, calm = []string{err.Error()}, 0
			continue
		}
		why = nil
		for i, f := range folders {
			got, err := readFolder(f.Dir())
			if err != nil {
				why = append(why, fmt.Sprintf("folder %d: %v", i, err))
				continue
			}
			for _, p := range slices.Sorted(maps.Keys(want)) {
				if data, ok := got[p]; !ok {
					why = append(why, fmt.Sprintf("folder %d lacks %s", i, p))
				} else if !bytes.Equal(data, want[p]) {
					why = append(why, fmt.Sprintf("folder %d has other content in %s", i, p))
				}
				delete(got, p)
			}
			for p := range got {
				why = append(why, fmt.Sprintf("folder %d also has %s", i, p))
			}
		}
		after, err := d.Info(ctx)
		if err != nil {
			return err
		}
		if len(why) > 0 || after.Seq != before.Seq {
			calm = 0
			continue
		}
		if calm++; calm == 2 {
			return nil
		}
	}
	return fmt.Errorf("the folders did not agree with the drive within 2 minutes: %s", strings.Join(why, "; "))
}

// account looks for every saved line. One that is not in a file now must have
// been taken out by someone who had read it, or be in a file that was deleted.
func account(ctx context.Context, d api.Drive, l *ledger, desks []*desk, r *FolderReport) error {
	now, err := readDrive(ctx, d)
	if err != nil {
		return err
	}
	current, copies := map[string]int{}, map[string]bool{}
	for p, data := range now {
		for line := range lines(data) {
			if strings.Contains(p, "(conflict ") {
				copies[line] = true
			} else {
				current[line]++
			}
		}
	}
	type last struct {
		change api.Change
		path   string
	}
	content, ends := map[string]map[string]int{}, map[string]last{}
	for after := int64(0); ; {
		page, err := d.Changes(ctx, after, 0)
		if err != nil {
			return err
		}
		for _, c := range page.Changes {
			if c.Entry.Kind != api.File {
				continue
			}
			was := content[c.Entry.ID]
			is := map[string]int{}
			if !c.Entry.Deleted {
				data, err := apitest.ReadAll(ctx, d, c.Entry.ID, c.Entry.Rev)
				if err != nil {
					return fmt.Errorf("rev %d of %s: %w", c.Entry.Rev, c.Entry.Path, err)
				}
				is = lines(data)
			}
			var plus, minus []string
			for line := range is {
				if was[line] == 0 {
					plus = append(plus, line)
					if strings.Contains(line, "\x00") {
						r.Violations = append(r.Violations, fmt.Sprintf("DAMAGED: commit %d by %s put zeros into %s: %q", c.Seq, c.Entry.Actor.Label, c.Entry.Path, line))
					}
				}
			}
			for line := range was {
				if is[line] == 0 {
					ends[line] = last{c, c.Entry.Path}
					minus = append(minus, line)
				}
			}
			r.Trace = append(r.Trace, fmt.Sprintf("%s commit %d by %s: %s %s, base %d, +%q -%q", c.Time.Local().Format("15:04:05.000"), c.Seq,
				c.Entry.Actor.Label, c.Kind, c.Entry.Path, c.PrevRev, slices.Sorted(slices.Values(plus)), slices.Sorted(slices.Values(minus))))
			for line := range is {
				if _, ok := ends[line]; !ok {
					ends[line] = last{}
				}
			}
			content[c.Entry.ID] = is
		}
		if after = page.Next; !page.More {
			break
		}
	}
	slices.Sort(r.Trace)
	// A delete and a save just after it can reach the drive as one new version.
	replaced := func(c api.Change) bool {
		return slices.ContainsFunc(l.deleted, func(d deletion) bool {
			return d.who == c.Entry.Actor.Label && d.file == c.Entry.Path && c.Time.After(d.at) && c.Time.Sub(d.at) < 5*time.Second
		})
	}
	for _, line := range slices.Sorted(maps.Keys(l.saved)) {
		s := l.saved[line]
		end, stored := ends[line]
		var w *desk
		for _, o := range desks {
			if s.who == fmt.Sprintf("p%d", o.id) {
				w = o
			}
		}
		risky := !s.synced && slices.ContainsFunc(w.kills, func(k time.Time) bool { return k.After(s.at) && k.Sub(s.at) < 5*time.Second })
		switch {
		case current[line] > 0:
			r.Current++
		case copies[line]:
			r.Copies++
		case l.removed[line], stored && (end.change.Entry.Deleted || replaced(end.change)):
			r.Removed++
		case !stored && risky:
			r.AtRisk++
		case !stored:
			r.Violations = append(r.Violations, fmt.Sprintf("LOST: %q, saved to %s by %s (%s, fsync %v), was never in the drive", line, s.file, s.who, s.how, s.synced))
		default:
			r.Violations = append(r.Violations, fmt.Sprintf("OVERWROTE: %q, saved to %s by %s (%s), was taken out of %s in commit %d by %s, who had not read it",
				line, s.file, s.who, s.how, end.path, end.change.Seq, end.change.Entry.Actor.Label))
		}
	}
	return nil
}
