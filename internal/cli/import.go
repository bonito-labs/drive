package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/bulk"
	"github.com/bonito-labs/drive/internal/names"
)

// importListed is how many names of one kind are printed. --json has them all.
const importListed = 20

// importFile is one file of the folder on its way, or a reason it is not.
type importFile struct {
	local, path string
	size        int64
	mode        fs.FileMode
	modTime     time.Time
	there       *api.Entry
	base        int64
	done        chan struct{} // closed once same, conflict and err are settled
	same        bool
	conflict    bool
	err         error
}

// importTotals is what is known so far of what there is to send.
type importTotals struct {
	files, bytes, looked atomic.Int64
	whole                atomic.Bool // the whole folder has been looked at
}

type importError struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

type importSummary struct {
	empty       []string       // missing empty folders, in walk order
	Make        int            `json:"empty_folders_to_create,omitempty"`
	Made        int            `json:"empty_folders_created,omitempty"`
	printed     string         // the drive as DRIVE:PATH takes it
	formClash   bool           // at least one match needs more than simple case folding
	Drive       string         `json:"drive"`
	To          string         `json:"to"`
	DryRun      bool           `json:"dry_run,omitempty"`
	Stopped     bool           `json:"stopped,omitempty"`
	Found       int            `json:"found"` // files that can be on the drive
	Send        int            `json:"to_send"`
	SendBytes   int64          `json:"to_send_bytes"`
	Sent        int            `json:"sent"`
	SentBytes   int64          `json:"sent_bytes"`
	Same        int            `json:"already_there"`
	Conflicts   []string       `json:"conflicts,omitempty"`
	CannotStore []importError  `json:"cannot_store,omitempty"`
	CaseClash   []importError  `json:"differ_in_case,omitempty"`
	Failed      []importError  `json:"failed,omitempty"`
	LeftOut     map[string]int `json:"left_out,omitempty"`
	Seconds     float64        `json:"seconds"`
}

func init() {
	registerFiles("import", "Copy a whole folder to a drive", `Usage: bonito import [options] FOLDER [DRIVE:PATH]

  bonito import ~/Photos team:photos
  bonito import --dry-run ~/work

DRIVE/PATH works too. Copies what is in FOLDER, including empty folders.
After a stop, run the same command again to go on.
Matching files are skipped. Files whose content or executable bit differs are
left alone and listed. Nothing is ever deleted.
Links, Bonito's own folders, version control data and installed dependencies stay here.
In an exported folder, the .bonito-export record at the top stays here too.
Finish an interrupted export before importing the folder.

With --git, brings the history of the branch a repository is on into an empty
folder of a drive: a drive commit for each commit, with its author and date.

  --git REPO    the repository
  --dry-run     say what would be sent, and send nothing
  --replace     replace files that differ; history keeps the old version
  -m MESSAGE    say why
`, func(flags *flag.FlagSet) fileRun {
		dry := flags.Bool("dry-run", false, "")
		replace := flags.Bool("replace", false, "")
		message := flags.String("m", "", "")
		git := flags.String("git", "", "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			if c.given("git") {
				switch {
				case *replace || *message != "":
					return Usagef("--git does not take --replace or -m.")
				case *git == "" || len(args) > 1:
					return Usagef("give the repository, and if you like one place to put it.")
				}
				if err := checkImportRoot(*git); err != nil {
					return err
				}
				return c.importGit(ctx, *git, strings.Join(args, ""), *dry)
			}
			if len(args) < 1 || len(args) > 2 {
				return Usagef("give a folder, and if you like where to put it.")
			}
			if err := checkImportRoot(args[0]); err != nil {
				return err
			}
			if err := findOwn(c.env).refuse(args[0]); err != nil {
				return err
			}
			return c.importFolder(ctx, args, *dry, *replace, *message)
		}
	})
}

func checkImportRoot(folder string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	full, err := filepath.Abs(folder)
	if err != nil {
		return err
	}
	// Abs can drop a dot before a separator even in an extended path.
	if windowsRenames(folder) || strings.HasPrefix(folder, `\\?\`) && full != filepath.Clean(folder) {
		return fmt.Errorf("%s: Windows can read a name that ends in a dot or a space as another one. Rename it. Nothing was uploaded.", oneLine(folder))
	}
	return nil
}

// openTarget reads DRIVE:PATH and DRIVE/PATH. What names no drive is a path in the default one.
func (c *fileCall) openTarget(ctx context.Context, arg string) (api.Drive, string, error) {
	typed := arg
	if err := c.paths(ctx, &arg); err != nil {
		return nil, "", err
	}
	if c.drive == "" && arg != "" {
		if first, rest, _ := strings.Cut(arg, "/"); first != "" && first != "." {
			d, err := openDrive(ctx, c.env, first)
			if err == nil {
				// DRIVE/DRAFT:PATH whose draft is not there.
				if part, _, _ := strings.Cut(rest, "/"); strings.Contains(part, ":") {
					if _, err := d.Stat(ctx, part); api.CodeOf(err) == api.CodeNotFound {
						name, _, _ := strings.Cut(part, ":")
						return nil, "", api.Errorf(api.CodeNotFound, "there is no draft %s of %s, so nothing was done. To use the name %s on that drive, add --drive %s.",
							clean(name), clean(first), clean(rest), quote(first))
					}
				}
				c.drive, c.typed = first, nil
				target, err := drivePath(rest)
				return d, target, err
			}
			if api.CodeOf(err) != api.CodeNotFound {
				return nil, "", err
			}
			if c.likeDrive(ctx, first) && !strings.Contains(rest, ":") {
				usual, err := c.open(ctx)
				if err != nil {
					return nil, "", err
				}
				if _, err := usual.Stat(ctx, first); api.CodeOf(err) == api.CodeNotFound {
					return nil, "", api.Errorf(api.CodeNotFound, "there is no drive %s, so nothing was done. For a folder of that name, add --drive. bonito drive list shows the drives.", clean(first))
				}
			}
		}
	}
	target, err := drivePath(arg)
	if err != nil {
		return nil, "", err
	}
	d, err := c.open(ctx)
	if err == nil {
		err = c.newName(ctx, d, typed, arg)
	}
	return d, target, err
}

// checkTarget refuses a place where every single file would be refused.
func checkTarget(ctx context.Context, d api.Drive, info api.DriveInfo, target string) error {
	if !names.Within(target, info.Prefix) {
		return api.Errorf(api.CodeForbidden, "This access covers only %s. Import into a path below it.", info.Prefix)
	}
	at := ""
	for part := range strings.SplitSeq(target, "/") {
		if part == "" {
			return nil
		}
		next := join(at, part)
		e, err := d.Stat(ctx, next)
		switch {
		case err == nil && e.Kind != api.Folder:
			return api.Errorf(api.CodeExists, "%s is a file on the drive, so nothing can go below it.", next)
		case api.CodeOf(err) == api.CodeNotFound:
			// A token for one folder cannot list what is above it.
			err := eachEntry(ctx, d, api.ListOptions{Folder: at}, func(entries []api.Entry) error {
				for _, e := range entries {
					if names.Fold(e.Name) == names.Fold(part) {
						if !strings.EqualFold(e.Name, part) {
							return api.Errorf(api.CodeExists, "The drive has %s, which matches %s after Unicode normalization and case folding. Use the spelling on the drive.",
								strconv.QuoteToASCII(e.Path), strconv.QuoteToASCII(next))
						}
						return api.Errorf(api.CodeExists, "The drive has %s, which differs from %s only in case. Write it the same way.", e.Path, next)
					}
				}
				return nil
			})
			if api.CodeOf(err) == api.CodeNotFound {
				return nil
			}
			return err
		case err != nil:
			return about(next, err)
		}
		at = next
	}
	return nil
}

func (c *fileCall) importFolder(ctx context.Context, args []string, dry, replace bool, note string) error {
	start := time.Now()
	root, err := filepath.EvalSymlinks(args[0])
	if err != nil {
		if runtime.GOOS != "windows" {
			return err
		}
		root = args[0] // EvalSymlinks can fail on a path through a junction.
	}
	if root, err = filepath.Abs(root); err != nil {
		return err
	}
	walk := root
	if info, err := os.Stat(root); err != nil {
		return err
	} else if !info.IsDir() {
		return Usagef("%q is not a folder. Use bonito put for one file.", args[0])
	} else if runtime.GOOS == "windows" {
		named, err := os.Stat(filepath.Clean(args[0]))
		if err != nil {
			return err
		}
		if !os.SameFile(named, info) {
			return fmt.Errorf("%s: That name opens a different folder. Nothing was uploaded.", oneLine(args[0]))
		}
		walk, err = walkRoot(args[0], named)
		if err != nil {
			return err
		}
	}
	arg := ""
	if len(args) == 2 {
		arg = args[1]
	}
	d, target, err := c.openTarget(ctx, arg)
	if err != nil {
		return err
	}
	info, err := d.Info(ctx)
	if err != nil {
		return err
	}
	if !dry && !info.Write {
		return api.Errorf(api.CodeForbidden, "This access is read only.")
	}
	if err := checkTarget(ctx, d, info, target); err != nil {
		return err
	}

	status := newLive(c.env.Stderr)
	defer status.stop()
	var listed atomic.Int64
	status.show(func() string { return fmt.Sprintf("Looking at the drive: %s files", count(int(listed.Load()))) })
	there := map[string]api.Entry{}
	err = eachEntry(ctx, d, api.ListOptions{Folder: target, Recursive: true}, func(entries []api.Entry) error {
		for _, e := range entries {
			there[names.Fold(e.Path)] = e
		}
		listed.Add(int64(len(entries)))
		return nil
	})
	if err != nil && api.CodeOf(err) != api.CodeNotFound {
		return stoppedEarly(ctx, err)
	}

	s := &importSummary{printed: c.spelled(ctx, info), Drive: info.Name, To: orTop(target), DryRun: dry, LeftOut: map[string]int{}}
	var totals importTotals
	looking, stopLooking := context.WithCancel(ctx)
	defer stopLooking()
	files, walked := lookAt(looking, walk, findOwn(c.env), target, info, there, replace, dry, s, &totals)
	// decided hands the files to send to yield, in path order, and notes the rest.
	decided := func(yield func(*importFile) bool) {
		for f := range files {
			select {
			case <-f.done:
			case <-ctx.Done():
				return
			}
			if f.err != nil {
				s.Failed = append(s.Failed, importError{f.path, f.err.Error()})
				continue
			}
			if !f.mode.IsDir() { // A blocked directory also reports a conflict.
				s.Found++
			}
			switch {
			case f.conflict:
				s.Conflicts = append(s.Conflicts, f.path)
			case f.same:
				s.Same++
			case !yield(f):
				return
			}
		}
	}
	// settle ends the walk, after which s is no longer written to.
	settle := func() error {
		stopLooking()
		err := walked()
		s.Make = len(s.empty)
		s.Send, s.SendBytes = int(totals.files.Load()), totals.bytes.Load()
		return err
	}
	if dry {
		status.show(func() string {
			return fmt.Sprintf("Looking at the folder: %s files", count(int(totals.looked.Load())))
		})
		decided(func(*importFile) bool { return true })
		err := settle()
		s.Seconds = time.Since(start).Seconds()
		status.stop()
		if ctx.Err() != nil || err != nil && !errors.Is(err, context.Canceled) {
			return stoppedEarly(ctx, err)
		}
		return c.printImport(s)
	}

	var confirmed struct {
		sync.Mutex
		bulk.Progress
	}
	began := time.Now()
	status.show(func() string {
		confirmed.Lock()
		p := confirmed.Progress
		confirmed.Unlock()
		return progressLine(p, &totals, time.Since(began))
	})
	if note == "" {
		note = "Import of " + filepath.Base(root)
	}
	result, err := bulk.Send(ctx, d, func(yield func(bulk.File, error) bool) {
		decided(func(f *importFile) bool { return yield(f.bulk(), nil) })
	}, bulk.Options{
		Message: note, Session: session(c.env), Reads: c.sources(ctx, d),
		Progress: func(p bulk.Progress) {
			confirmed.Lock()
			defer confirmed.Unlock()
			confirmed.Progress = p
		},
	})
	whole := totals.whole.Load()
	walkErr := settle()
	if err == nil && walkErr == nil {
		for paths := range slices.Chunk(s.empty, api.MaxOps) {
			ops := make([]api.Op, len(paths))
			for i, p := range paths {
				ops[i] = api.Op{Kind: api.OpMkdir, Path: p}
			}
			var committed api.CommitResult
			if committed, err = c.commit(ctx, d, note, ops); err != nil {
				break
			}
			for _, op := range committed.Results {
				if op.Outcome == api.Applied {
					s.Made++
				}
			}
		}
	}
	s.Seconds = time.Since(start).Seconds()
	status.stop()
	if err == nil && walkErr != nil && !errors.Is(walkErr, context.Canceled) {
		err = walkErr
	}
	s.Sent, s.SentBytes = result.Files, result.Bytes
	for _, r := range result.Refused {
		s.Failed = append(s.Failed, importError{r.File.Path, message(r.Err)})
	}
	if err == nil {
		return c.printImport(s)
	}
	s.Stopped = true
	if c.json {
		if err := c.printJSON(s); err != nil {
			return err
		}
	}
	of := count(s.Send)
	if !whole {
		of = "at least " + of
	}
	done := fmt.Sprintf("The drive confirmed %s of %s files. Run the same command again to go on.", count(s.Sent), of)
	if ctx.Err() != nil {
		return Exit(ExitFailed, errors.New("Stopped. "+done))
	}
	return Exit(exitStatus(err), fmt.Errorf("%s %s", message(err), done))
}

func stoppedEarly(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return Exit(ExitFailed, errors.New("Stopped before anything was sent. Run the same command again to go on."))
	}
	return err
}

// lookAt walks the folder and compares it with the drive while the caller sends.
// The channel has every file in path order. walked waits for the walk to end.
func lookAt(ctx context.Context, root string, own ownFolders, target string, dest api.DriveInfo, there map[string]api.Entry, replace, dry bool, s *importSummary, totals *importTotals) (files <-chan *importFile, walked func() error) {
	order := make(chan *importFile, 1<<17) // far ahead of the sending, so that the total is soon known
	work := make(chan *importFile)
	var wg sync.WaitGroup
	var err error
	wg.Go(func() {
		defer close(order)
		defer close(work)
		err = walkFolder(ctx, root, own, target, dest, there, s, func(f *importFile) error {
			f.done = make(chan struct{})
			for _, to := range []chan *importFile{order, work} {
				select {
				case to <- f:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		})
	})
	var workers sync.WaitGroup
	for range 16 {
		workers.Go(func() {
			for f := range work {
				f.judge(replace, dry, totals)
				close(f.done)
			}
		})
	}
	wg.Go(func() {
		workers.Wait()
		totals.whole.Store(ctx.Err() == nil)
	})
	return order, func() error {
		wg.Wait()
		return err
	}
}

// judge decides whether a file has to be sent. A file that the drive has is read
// to see whether it is the same. A dry run opens the others too, to see that it
// can.
func (f *importFile) judge(replace, dry bool, totals *importTotals) {
	if f.err != nil || f.conflict {
		return
	}
	totals.looked.Add(1)
	switch e := f.there; {
	case e != nil && e.Kind == api.File && e.Size == f.size:
		var cid string
		cid, f.err = localCID(f.local)
		f.same = cid == e.CID && f.executable() == e.Exec
	case dry:
		h, err := openRegular(f.local)
		if f.err = err; err == nil {
			h.Close()
		}
	}
	if f.err != nil || f.same {
		return
	}
	if e := f.there; e != nil {
		if e.Kind != api.File || !replace {
			f.conflict = true
			return
		}
		f.base = e.Rev
	}
	totals.files.Add(1)
	totals.bytes.Add(f.size)
}

// walkFolder emits, in path order, the files that can go to the drive, and notes
// in s the names that cannot.
func walkFolder(ctx context.Context, root string, own ownFolders, target string, dest api.DriveInfo, there map[string]api.Entry, s *importSummary, emit func(*importFile) error) error {
	taken := map[string]string{} // folded drive path to the local name that has it
	// WalkDir visits a directory immediately before its first child, or
	// visits it again on a read error. Neither means the directory is empty.
	var pending, pendingPath string
	err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if file == root {
			return walkErr
		}
		if pending != "" {
			if file != pending && filepath.Dir(file) != pending {
				s.empty = append(s.empty, pendingPath)
			}
			pending = ""
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		skip := func() error {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case walkErr != nil:
			if err := emit(&importFile{path: join(target, rel), err: walkErr}); err != nil {
				return err
			}
			return skip()
		case names.Local(rel):
			name := entry.Name()
			for _, prefix := range []string{"._", ".nfs"} {
				if strings.HasPrefix(name, prefix) {
					name = prefix + "*"
				}
			}
			s.LeftOut[name]++
			return skip()
		case own.hasEntry(file, entry):
			s.LeftOut[ownFolder]++
			return skip()
		case unopenable(entry.Name()):
			s.CannotStore = append(s.CannotStore, importError{rel, unopenableName})
			return skip()
		case !entry.IsDir() && entry.Type()&fs.ModeSymlink != 0:
			s.LeftOut["links"]++
			return nil
		case junction(file, entry.Type()):
			s.LeftOut["junctions"]++
			return nil
		case !entry.IsDir() && !entry.Type().IsRegular():
			s.LeftOut["sockets, pipes and devices"]++
			return nil
		case rel == exportMark && entry.Type().IsRegular() && isExportMarker(file, dest):
			s.LeftOut[exportMark]++
			return nil
		}
		p, err := names.Clean(join(target, rel))
		if err != nil {
			s.CannotStore = append(s.CannotStore, importError{rel, message(err)})
			return skip()
		}
		key := names.Fold(p)
		on, onDrive := there[key]
		if other, ok := taken[key]; ok {
			reason := "the same name as " + other + " but for case"
			// Normalization can make two distinct local spellings look identical.
			if !strings.EqualFold(rel, other) {
				s.formClash = true
				reason = fmt.Sprintf("matches %s after Unicode normalization and case folding (%s and %s)",
					other, strconv.QuoteToASCII(rel), strconv.QuoteToASCII(other))
			}
			s.CaseClash = append(s.CaseClash, importError{rel, reason})
			return skip()
		}
		taken[key] = rel
		if onDrive && on.Path != p {
			reason := "the drive has " + on.Path
			if !strings.EqualFold(p, on.Path) {
				s.formClash = true
				reason = fmt.Sprintf("the drive has %s, which matches %s after Unicode normalization and case folding",
					strconv.QuoteToASCII(on.Path), strconv.QuoteToASCII(join(target, rel)))
			}
			s.CaseClash = append(s.CaseClash, importError{rel, reason})
			return skip()
		}
		if entry.IsDir() {
			if onDrive && on.Kind != api.Folder {
				if err := emit(&importFile{path: p, mode: fs.ModeDir, conflict: true}); err != nil {
					return err
				}
				return filepath.SkipDir
			}
			if !onDrive {
				pending, pendingPath = file, p
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return emit(&importFile{path: join(target, rel), err: err})
		}
		f := &importFile{local: file, path: p, size: info.Size(), mode: info.Mode(), modTime: info.ModTime()}
		if onDrive {
			f.there = &on
		}
		return emit(f)
	})
	if err == nil && pending != "" {
		s.empty = append(s.empty, pendingPath)
	}
	return err
}

// unopenable reports a name that Windows reads as another one, or as none: it
// drops the dots and spaces at the end.
func unopenable(name string) bool {
	return runtime.GOOS == "windows" && strings.TrimRight(name, ". ") != name
}

const unopenableName = "Windows cannot open a name that ends in a dot or a space. Rename it."

// junction reports a link to a folder of the kind that only Windows has.
func junction(file string, mode fs.FileMode) bool {
	if runtime.GOOS != "windows" || mode&fs.ModeIrregular == 0 {
		return false
	}
	_, err := os.Readlink(file)
	return err == nil
}

func (f *importFile) executable() bool {
	if f.there != nil && runtime.GOOS == "windows" {
		return f.there.Exec
	}
	return f.mode&0o111 != 0
}

func (f *importFile) bulk() bulk.File {
	return bulk.File{Path: f.path, Size: f.size, Base: f.base, ModTime: f.modTime, Exec: f.executable(),
		Open: func() (bulk.Source, error) { return openRegular(f.local) }}
}

// openRegular opens a file that was a plain file when the folder was looked at.
// Opening a pipe or following a link that took its place would read what the
// caller did not ask to import.
func openRegular(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a plain file any more", path)
	}
	return os.Open(path)
}

func (c *fileCall) printImport(s *importSummary) error {
	status := 0
	switch {
	case s.DryRun:
	case len(s.Failed)+len(s.CannotStore)+len(s.CaseClash) > 0:
		status = ExitFailed
	case len(s.Conflicts) > 0:
		status = ExitConflict
	}
	var err error
	if c.json {
		err = c.printJSON(s)
	} else {
		err = writeImport(c.env.Stdout, s)
	}
	if err == nil && status != 0 {
		err = Exit(status, nil)
	}
	return err
}

func writeImport(w io.Writer, s *importSummary) error {
	out := &strings.Builder{}
	where := oneLine(cmp.Or(s.printed, s.Drive) + ":" + s.To)
	took := time.Duration(s.Seconds * float64(time.Second)).Round(100 * time.Millisecond)
	if s.DryRun {
		fmt.Fprintf(out, "Would send %s (%s) to %s. Already there: %s. Nothing was sent.\n", fileCount(s.Send), readable(s.SendBytes), where, count(s.Same))
	} else {
		fmt.Fprintf(out, "Imported %s (%s) to %s in %s. Already there: %s.\n", fileCount(s.Sent), readable(s.SentBytes), where, took, count(s.Same))
	}
	if s.DryRun && s.Make > 0 {
		fmt.Fprintf(out, "Empty folders to create: %s.\n", count(s.Make))
	} else if s.Made > 0 {
		fmt.Fprintf(out, "Empty folders created: %s.\n", count(s.Made))
	}
	list := func(title string, lines []string) {
		if len(lines) == 0 {
			return
		}
		fmt.Fprintf(out, "%s: %s\n", title, count(len(lines)))
		for _, line := range lines[:min(len(lines), importListed)] {
			fmt.Fprintf(out, "  %s\n", oneLine(line))
		}
		if more := len(lines) - importListed; more > 0 {
			fmt.Fprintf(out, "  and %s more; --json lists them all\n", count(more))
		}
	}
	why := func(errs []importError) []string {
		lines := make([]string, len(errs))
		for i, e := range errs {
			lines[i] = e.Path + ": " + e.Error
		}
		return lines
	}
	if len(s.Conflicts) > 0 {
		list("Different on the drive and left alone", s.Conflicts)
		fmt.Fprintln(out, "--replace updates files. If a file and a folder share a name, rename one.")
	}
	list("Cannot be stored", why(s.CannotStore))
	clashes := "Names that differ only in case"
	if s.formClash {
		clashes = "Names that match after Unicode normalization and case folding"
	}
	list(clashes, why(s.CaseClash))
	list("Not imported", why(s.Failed))
	if len(s.LeftOut) > 0 {
		var kinds []string
		for _, name := range slices.Sorted(maps.Keys(s.LeftOut)) {
			kinds = append(kinds, fmt.Sprintf("%s (%s)", name, count(s.LeftOut[name])))
		}
		fmt.Fprintf(out, "Left out: %s\n", oneLine(strings.Join(kinds, ", ")))
	}
	_, err := io.WriteString(w, out.String())
	return err
}

func progressLine(p bulk.Progress, totals *importTotals, spent time.Duration) string {
	if p.NoAnswer {
		return "The server does not answer. The import goes on if it is back within a minute."
	}
	whole := totals.whole.Load()
	files, size := int(totals.files.Load()), totals.bytes.Load()
	line := fmt.Sprintf("%s of %s files, %s of %s", count(p.Files), count(files), readable(p.Bytes), readable(size))
	if !whole {
		line += " so far"
	}
	if p.Refused > 0 {
		line += fmt.Sprintf(", %s refused", count(p.Refused))
	}
	if p.Files > 0 && spent > time.Second {
		line += fmt.Sprintf(", %s files/s", count(int(float64(p.Files)/spent.Seconds())))
		// A file costs about as much as a few kilobytes of content, so both count.
		const perFile = 4 << 10
		done, all := float64(p.Bytes)+perFile*float64(p.Files+p.Refused), float64(size)+perFile*float64(files)
		if whole {
			left := time.Duration(float64(spent) * max(all-done, 0) / done)
			line += fmt.Sprintf(", %s left", left.Round(time.Second))
		}
	}
	return line
}

// liveLine shows what is going on: one line that changes on a terminal, and a new
// line now and then elsewhere.
type liveLine struct {
	w        io.Writer
	terminal bool
	mu       sync.Mutex
	line     func() string
	wrote    bool
	done     chan struct{}
	once     sync.Once
	wg       sync.WaitGroup
}

func newLive(w io.Writer) *liveLine {
	s := &liveLine{w: w, terminal: isOutTerminal(w), done: make(chan struct{})}
	every := 5 * time.Second
	if s.terminal {
		every = 200 * time.Millisecond
	}
	s.wg.Go(func() {
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				s.mu.Lock()
				s.print()
				s.mu.Unlock()
			case <-s.done:
				return
			}
		}
	})
	return s
}

func (s *liveLine) print() {
	if s.line == nil {
		return
	}
	if s.terminal {
		fmt.Fprintf(s.w, "\r\x1b[K%s", s.line())
		s.wrote = true
		return
	}
	fmt.Fprintln(s.w, s.line())
}

func (s *liveLine) show(line func() string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clear()
	s.line = line
}

func (s *liveLine) clear() {
	if s.wrote {
		fmt.Fprint(s.w, "\r\x1b[K")
		s.wrote = false
	}
}

func (s *liveLine) stop() {
	s.once.Do(func() {
		close(s.done)
		s.wg.Wait()
		s.show(nil)
	})
}

// count writes a number with a comma every three digits.
func count(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func fileCount(n int) string {
	if n == 1 {
		return "1 file"
	}
	return count(n) + " files"
}

func readable(n int64) string {
	if n < 1000 {
		return fmt.Sprintf("%d B", n)
	}
	v, unit := float64(n)/1000, 0
	for v >= 1000 && unit < 3 {
		v, unit = v/1000, unit+1
	}
	return fmt.Sprintf("%.1f %s", v, []string{"KB", "MB", "GB", "TB"}[unit])
}
