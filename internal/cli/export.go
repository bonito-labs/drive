package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/semaphore"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/client"
	"github.com/bonito-labs/drive/internal/gitio"
	"github.com/bonito-labs/drive/internal/history"
	"github.com/bonito-labs/drive/internal/names"
)

const (
	exportMark = ".bonito-export"
	exportTemp = ".bonito-tmp-"
	gitRef     = "refs/heads/main"

	// exportBlocks bounds the blocks of large files in flight, and so in memory.
	exportBlocks = 12
)

func init() {
	registerFiles("export", "Take files, or their whole history, off a drive", `Usage: bonito export [options] FOLDER [DRIVE:PATH]
       bonito export --git DIR [DRIVE:PATH]
       bonito export --for-offline FOLDER [DRIVE:PATH]
       bonito export --check-offline [--compare-server] FOLDER

  bonito export ~/copy team:
  bonito export --at 3d ~/last-week team:docs
  bonito export --resume ~/last-week team:docs
  bonito export --git ~/team.git-copy team:

DRIVE/PATH works too. Unless you use --resume, give an empty folder,
a new one, or an earlier export.
Without --at, repeating an interrupted folder export finishes the original
commit first. Run it once more to include newer changes. A time like 3d
changes as time passes. To finish that copy, use --resume instead of --at.

  --resume      fill missing files at the saved commit. Check existing files
                by content and leave them alone. Differences give status 1.
                Without a .bonito-export record, also give --at NUMBER.
                This pins the folder to that commit, even if it has files.
                Resume needs a disk that supports hard links. It cannot
                resume an offline copy or a Git export.

  --for-offline     write a new Windows-compatible folder and a sibling
                    FOLDER.bonito-offline.json receipt. Keep both together.
                    Use a fresh name after an interruption. No refresh.
  --check-offline   compare local files with the receipt without connecting.
  --compare-server  also compare by original ID on the drive, read-only.
                    Checks never upload or delete. Differences exit 1.
                    Use --json for every path, ID and original revision.

  --git DIR     make a git repository with every commit of the drive. Run it
                again to add what is new. DIR - prints a stream for
                git -c core.ignorecase=false fast-import. Git for Windows
                can refuse a stream with a name like a:b.txt at the top.
                Import that stream on another system.
                The command reports files missing from the last commit
                due to read access or a drive name on Windows. If files
                are missing or DIR could not be updated, it reports why
                and exits with status 1.
  --at WHEN     take the drive as it was at a commit number, a time back
                such as 3d, or a time such as "2026-12-24 15:04". A date
                or minute includes all saves through its end. If a time
                occurs twice, give its offset, as in 2026-11-01T01:30:59-07:00
`, func(flags *flag.FlagSet) fileRun {
		git := flags.String("git", "", "")
		at := flags.String("at", "", "")
		resume := flags.Bool("resume", false, "")
		prepare := flags.Bool("for-offline", false, "")
		check := flags.Bool("check-offline", false, "")
		server := flags.Bool("compare-server", false, "")
		return func(ctx context.Context, c *fileCall, args []string) error {
			offline := c.given("for-offline") || c.given("check-offline") || c.given("compare-server")
			if c.given("resume") && (!*resume || offline || c.given("git")) {
				return Usagef("Use --resume only for a folder export, without --git or offline options.")
			}
			if offline {
				return c.offline(ctx, args, *prepare, *check, *server)
			}
			if *resume && c.given("at") {
				if _, err := strconv.ParseInt(*at, 10, 64); err != nil {
					return Usagef("With --resume, leave out --at to use the saved commit, or give a commit number.")
				}
			}
			folder := ""
			if *git == "" {
				if c.given("git") {
					return Usagef("--git needs a folder.")
				}
				if len(args) == 0 || args[0] == "" {
					return Usagef("give a folder to write into.")
				}
				folder, args = args[0], args[1:]
			}
			if len(args) > 1 {
				return Usagef("give one drive folder at most.")
			}
			arg := ""
			if len(args) == 1 {
				arg = args[0]
			}
			if *git != "-" {
				if err := refuseOfflineRefresh(cmp.Or(folder, *git)); err != nil {
					return err
				}
			}
			d, part, err := c.openTarget(ctx, arg)
			if err != nil {
				return err
			}
			info, err := d.Info(ctx)
			if err != nil {
				return err
			}
			if !names.Within(part, info.Prefix) && !names.Within(info.Prefix, part) {
				return api.Errorf(api.CodeForbidden, "This access covers only %s.", info.Prefix)
			}
			seq := int64(0)
			if *at != "" {
				if seq, err = seqAt(ctx, d, info, *at); err != nil {
					return err
				}
			}
			if *git != "" {
				return c.exportGit(ctx, d, info, *git, part, seq)
			}
			return c.exportFiles(ctx, d, info, folder, part, seq, *resume)
		}
	})
}

// seqAt reads a commit number, or a time as the last commit made until then.
func seqAt(ctx context.Context, d api.Drive, info api.DriveInfo, text string) (int64, error) {
	if n, err := strconv.ParseInt(text, 10, 64); err == nil {
		if n < 1 || n > info.Seq {
			return 0, Usagef("there is no commit %d. The last one is %d.", n, info.Seq)
		}
		return n, nil
	}
	when, err := parseMoment(text)
	if err != nil {
		return 0, err
	}
	seq, err := history.At(ctx, d, when)
	if err == nil && seq == 0 {
		return 0, fmt.Errorf("Nothing was on the drive yet at %s.", exactMoment(when))
	}
	return seq, err
}

// gitCommand runs git on a repository with its hooks and helpers off.
func gitCommand(ctx context.Context, repo string, args ...string) *exec.Cmd {
	all := []string{"-c", "core.hooksPath=" + os.DevNull, "-c", "protocol.allow=never", "-c", "core.fsmonitor=false",
		"-c", "log.showSignature=false", "-c", "core.autocrlf=false", "-c", "core.eol=lf", "-c", "core.longpaths=true", "-C", repo}
	cmd := exec.CommandContext(ctx, "git", append(all, args...)...)
	for _, v := range childEnv(false) {
		// These would point git at another repository or let it run a program.
		if !strings.HasPrefix(v, "GIT_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "GIT_NO_REPLACE_OBJECTS=1")
	return cmd
}

func gitOutput(ctx context.Context, repo string, args ...string) (string, error) {
	return gitWith(ctx, repo, "", "", args...)
}

// gitWith also gives git input, and may have it use another index.
func gitWith(ctx context.Context, repo, index, input string, args ...string) (string, error) {
	var out, errOut bytes.Buffer
	cmd := gitCommand(ctx, repo, args...)
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(input), &out, &errOut
	if err := cmd.Run(); err != nil {
		return "", gitError(err, errOut.String())
	}
	return out.String(), nil
}

func gitError(err error, said string) error {
	if errors.Is(err, exec.ErrNotFound) {
		return errors.New("git is not installed here. Install it, or use bonito export --git - to get the stream.")
	}
	if said = strings.TrimSpace(said); said != "" {
		lines := strings.Split(said, "\n")
		return fmt.Errorf("git: %s", oneLine(lines[0]))
	}
	return fmt.Errorf("git: %w", err)
}

type gitSummary struct {
	To           string   `json:"to"`
	Commits      int      `json:"commits"`
	Upto         int64    `json:"up_to"`
	EmptyFolders int      `json:"empty_folders_left_out,omitempty"`
	Unreadable   []string `json:"not_readable,omitempty"`
	Missing      []string `json:"missing_from_last_commit,omitempty"`
	GitNames     []string `json:"names_git_cannot_hold,omitempty"`
	Early        int      `json:"dated_1970,omitempty"`
	Heads        []string `json:"not_checked_out,omitempty"`
	Behind       string   `json:"files_not_updated,omitempty"` // why
	ShortNames   []string `json:"short_name_clashes,omitempty"`
	Seconds      float64  `json:"seconds"`
}

func (c *fileCall) exportGit(ctx context.Context, d api.Drive, info api.DriveInfo, dir, part string, upTo int64) error {
	start := time.Now()
	if upTo == 0 {
		upTo = info.Seq
	}
	if part != "" {
		switch e, err := d.Stat(ctx, part); {
		case err == nil && e.Kind != api.Folder:
			return fmt.Errorf("%s is a file. Name a folder.", part)
		case api.CodeOf(err) == api.CodeNotFound:
			// A folder that is gone still has a history.
			page, herr := d.History(ctx, api.HistoryOptions{Path: part, Limit: 1})
			if herr != nil {
				return herr
			}
			if len(page.Changes) == 0 && !page.More {
				return about(part, err)
			}
		case err != nil:
			return about(part, err)
		}
	}
	opt := gitio.Options{Part: part, Ref: gitRef, UpTo: upTo, Info: info}
	status := newLive(c.env.Stderr)
	defer status.stop()
	var done atomic.Int64
	opt.Progress = func(n int, _ int64) { done.Store(int64(n)) }

	if dir == "-" {
		if isOutTerminal(c.env.Stdout) {
			return Usagef("this prints a long stream. Send it to a file or to git fast-import.")
		}
		out := gitio.NewWriter(c.env.Stdout)
		stats, err := gitio.Export(ctx, d, out, opt)
		if err == nil {
			err = out.Close()
		}
		if err != nil {
			return err
		}
		writeGitLeftOut(c.env.Stderr, stats)
		if len(stats.Missing) > 0 {
			return Exit(ExitFailed, nil)
		}
		return nil
	}

	opt.WindowsGit = runtime.GOOS == "windows"
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	status.show(func() string { return "Checking the export folder" })
	old, err := openExportRepo(ctx, dir, info, part, &opt)
	if err != nil {
		return err
	}
	var stats gitio.Stats
	switch {
	case upTo > opt.After:
		status.show(func() string { return fmt.Sprintf("%s commits written", count(int(done.Load()))) })
		stats, err = fastImport(ctx, d, dir, opt)
	case !opt.Checked && opt.After > 0:
		stats, err = gitio.Export(ctx, d, nil, opt)
	}
	if err != nil {
		return err
	}
	if stats.MissingDriveName {
		slices.Sort(stats.GitNames)
		stats.GitNames = slices.Compact(stats.GitNames)
	}
	s := gitSummary{To: dir, Upto: upTo, Commits: stats.Commits, EmptyFolders: stats.EmptyFolders,
		Unreadable: stats.Unreadable, Missing: stats.Missing, GitNames: stats.GitNames, Early: stats.Early}
	status.stop()
	// The commit that the files are at, if they could not be brought up to date before.
	behind, _ := gitOutput(ctx, dir, "config", "--local", "--get", "bonito.behind")
	behind = strings.TrimSpace(behind)
	// A tracked name may now reach a different file. Even a deletion by
	// read-tree would then remove that file.
	if s.ShortNames, err = gitShortNames(ctx, dir); err != nil {
		return err
	}
	if s.Commits > 0 || behind != "" {
		// The files are brought up to date too, but never over what was changed here.
		from := cmp.Or(behind, old)
		if from != "" {
			// A file that only got another time was not changed here.
			_, _ = gitOutput(ctx, dir, "update-index", "-q", "--refresh")
		}
		if behind == "" {
			at := old
			if at == "" {
				at, _ = gitOutput(ctx, dir, "rev-parse", "--verify", gitRef)
			}
			_, _ = gitOutput(ctx, dir, "config", "--local", "bonito.behind", strings.TrimSpace(at))
		}
		if len(s.ShortNames) == 0 {
			from, err = s.checkoutGit(ctx, dir, from)
		}
		if err != nil {
			s.Behind = err.Error()
			fmt.Fprintf(c.env.Stderr, "The files in %s were left as they are: %s\n", oneLine(dir), oneLine(s.Behind))
			// Git may have written some of them before it failed. If this
			// cannot be noted, the next run says again what is in the way.
			// A file that export did not write must not be noted as its own.
			if !errors.As(err, new(inTheWay)) {
				_ = noteWritten(ctx, dir, from)
			}
		} else if len(s.ShortNames) > 0 {
			if err := noteBehind(ctx, dir, from); err != nil {
				return err
			}
		} else {
			_, _ = gitOutput(ctx, dir, "config", "--local", "--unset", "bonito.behind")
			_, _ = gitOutput(ctx, dir, "update-ref", "-d", behindRef)
		}
	}
	if info.Prefix == "" && info.Draft == "" && !stats.MissingDriveName && len(s.Missing) == 0 && (s.Commits > 0 || old != "" && !opt.Checked) {
		// Only a hint. If it cannot be saved, check again next time.
		if tip, err := gitOutput(ctx, dir, "rev-parse", "--verify", gitRef); err == nil {
			_, _ = gitOutput(ctx, dir, "config", "--local", "bonito.checked", checkedTip(strings.TrimSpace(tip), opt.WindowsGit))
		}
	}
	s.Seconds = time.Since(start).Seconds()
	if c.json {
		if err := c.printJSON(s); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(c.env.Stdout, "Added %s to %s, up to commit %d of the drive.\n", commitCount(s.Commits), oneLine(dir), s.Upto)
		writeGitLeftOut(c.env.Stdout, stats)
		listSome(c.env.Stdout, "Only in the history, as git would run programs that the files next to it name", s.Heads)
		listSome(c.env.Stdout, "Not as in the history next to it, as Windows uses one name as the short name of another file", s.ShortNames)
	}
	if stats.MissingDriveName || len(s.Missing) > 0 || s.Behind != "" || len(s.ShortNames) > 0 {
		return Exit(ExitFailed, nil)
	}
	return nil
}

const sparseMark = "# Written by bonito export."

// hideHeads tells git to keep files out of the folder that would make git take a
// part of it for another repository.
func hideHeads(ctx context.Context, dir, tree string) ([]string, error) {
	var heads []string
	layout := names.Layout{}
	for p := range strings.SplitSeq(tree, "\x00") {
		layout.Add(p)
	}
	for p := range strings.SplitSeq(tree, "\x00") {
		if layout.Head(p) {
			heads = append(heads, p)
		}
	}
	file := filepath.Join(dir, ".git", "info", "sparse-checkout")
	before, err := os.ReadFile(file)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if len(heads) == 0 {
			return nil, nil
		}
	case err != nil:
		return nil, err
	case !strings.HasPrefix(string(before), sparseMark):
		if len(heads) == 0 {
			return nil, nil
		}
		return heads, fmt.Errorf("git would run what is next to %s, and this repository has a sparse checkout of its own.", heads[0])
	}
	text := sparseMark + "\n/*\n"
	escape := strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`, " ", `\ `)
	for _, p := range heads {
		text += "!/" + escape.Replace(p) + "\n"
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		return nil, err
	}
	for _, set := range [][2]string{{"core.sparseCheckout", "true"}, {"core.sparseCheckoutCone", "false"}} {
		if _, err := gitOutput(ctx, dir, "config", set[0], set[1]); err != nil {
			return nil, err
		}
	}
	return heads, nil
}

func commitCount(n int) string {
	if n == 1 {
		return "1 commit"
	}
	return count(n) + " commits"
}

// behindRef keeps git from pruning the tree that bonito.behind names.
const behindRef = "refs/bonito/behind"

// noteWritten records which files a failed update had already written, or they
// count as changed here and no later run can go on. A file counts when it holds
// what the last commit has. from is what the files were at before.
func noteWritten(ctx context.Context, dir, from string) error {
	list, err := gitOutput(ctx, dir, "ls-tree", "-r", "-z", "--full-tree", gitRef)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var files [][3]string // mode, blob and path
	var paths strings.Builder
	for line := range strings.SplitSeq(list, "\x00") {
		meta, p, ok := strings.Cut(line, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 || f[1] != "blob" || strings.HasPrefix(p, `"`) || strings.ContainsAny(p, "\r\n") || shortNameOf(root, p) != "" {
			continue
		}
		if info, err := root.Lstat(p); err != nil || !info.Mode().IsRegular() {
			continue
		}
		h, err := root.Open(p)
		if err != nil {
			continue // held by another program
		}
		h.Close()
		files = append(files, [3]string{f[0], f[2], p})
		paths.WriteString(p + "\n")
	}
	ids, err := gitWith(ctx, dir, "", paths.String(), "hash-object", "--no-filters", "--stdin-paths")
	if err != nil {
		return err
	}
	var written strings.Builder
	for i, id := range strings.Fields(ids) {
		if f := files[i]; id == f[1] {
			written.WriteString(f[0] + " " + f[1] + "\t" + f[2] + "\x00")
		}
	}
	// The tree is what was there before plus what was written, and nothing that
	// the person may have staged.
	if _, err := os.Stat(filepath.Join(dir, ".git", "index")); err != nil {
		from = "" // no file was ever checked out
	}
	tree, err := editedTree(ctx, dir, from, written.String(), "--index-info")
	if err != nil {
		return err
	}
	if err := noteBehind(ctx, dir, tree); err != nil {
		return err
	}
	_, err = gitWith(ctx, dir, "", written.String(), "update-index", "-z", "--index-info")
	return err
}

// editedTree applies an index update without touching the person's index.
func editedTree(ctx context.Context, dir, from, input string, flags ...string) (string, error) {
	temp, err := filepath.Abs(filepath.Join(dir, ".git", "bonito-index"))
	if err != nil {
		return "", err
	}
	_ = os.Remove(temp)
	defer os.Remove(temp)
	read := []string{"read-tree", "--empty"}
	if from != "" {
		read = []string{"read-tree", from}
	}
	var tree string
	for _, args := range [][]string{read, append([]string{"update-index", "-z"}, flags...), {"write-tree"}} {
		if tree, err = gitWith(ctx, dir, temp, input, append([]string{"-c", "core.protectNTFS=false"}, args...)...); err != nil {
			return "", err
		}
	}
	return strings.TrimSpace(tree), nil
}

func noteBehind(ctx context.Context, dir, tree string) error {
	// Git has the empty tree without storing it, and fsck misses it behind a ref.
	if names, err := gitOutput(ctx, dir, "ls-tree", tree); err != nil {
		return err
	} else if names != "" {
		if _, err := gitOutput(ctx, dir, "update-ref", behindRef, tree); err != nil {
			return err
		}
	}
	_, err := gitOutput(ctx, dir, "config", "--local", "bonito.behind", tree)
	return err
}

// On Windows, creating a long name can also create an alias. At each
// level, write ordinary names (0) before possible short names (1), so we
// can check which aliases Windows actually gave them before writing more.
// Even a folder like sub~1 can itself contain both kinds of names.
var fitsShortName = regexp.MustCompile(`^[^ .]{1,8}(\.[^ .]{1,3})?$`)

func shortNameOrder(p string) string {
	var key strings.Builder
	for name := range strings.SplitSeq(p, "/") {
		if strings.Contains(name, "~") && fitsShortName.MatchString(name) {
			key.WriteByte('1')
		} else {
			key.WriteByte('0')
		}
	}
	return strings.TrimRight(key.String(), "0")
}

// checkoutGit returns the tree reached even when the next update fails.
func (s *gitSummary) checkoutGit(ctx context.Context, dir, from string) (string, error) {
	paths, err := gitOutput(ctx, dir, "ls-tree", "-r", "-z", "--name-only", "--full-tree", gitRef)
	if err != nil {
		return from, err
	}
	if s.Heads, err = hideHeads(ctx, dir, paths); err != nil {
		return from, err
	}
	if err := checkInTheWay(ctx, dir, from, paths, s.Heads); err != nil {
		return from, err
	}
	groups := map[string][]string{"": nil}
	pending := map[string]bool{}
	var root *os.Root
	if runtime.GOOS == "windows" && strings.Contains(paths, "~") {
		// Defer only additions. Removing an existing path temporarily
		// could discard a local edit or recreate a local deletion.
		if from != "" {
			paths, err = gitOutput(ctx, dir, "diff-tree", "--no-renames", "--diff-filter=A", "--name-only", "-r", "-z", from, gitRef)
			if err != nil {
				return from, err
			}
		}
		root, err = os.OpenRoot(dir)
		if err != nil {
			return from, err
		}
		defer root.Close()
		for p := range strings.SplitSeq(paths, "\x00") {
			if strings.Contains(p, "~") {
				if key := shortNameOrder(p); key != "" {
					groups[key] = append(groups[key], p)
					pending[p] = true
				}
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(groups)) {
		for _, p := range groups[key] {
			if other := shortNameOf(root, p); other != "" {
				s.ShortNames = append(s.ShortNames, p+" is the short name of "+other)
			} else {
				delete(pending, p)
			}
		}
		to := gitRef
		if len(pending) > 0 {
			var later strings.Builder
			for p := range pending {
				later.WriteString(p + "\x00")
			}
			to, err = editedTree(ctx, dir, gitRef, later.String(), "--force-remove", "--stdin")
			if err != nil {
				return from, err
			}
		}
		if to == from {
			continue
		}
		args := []string{"read-tree", "-m", "-u"}
		if from != "" {
			args = append(args, from)
		}
		if _, err = gitOutput(ctx, dir, append(args, to)...); err != nil {
			return from, err
		}
		from = to
	}
	return from, nil
}

type inTheWay string

func (p inTheWay) Error() string {
	return fmt.Sprintf("%s is in the way, and export did not write it. Move it and export again.", string(p))
}

// checkInTheWay looks for what git would replace where it adds a file. Git takes
// an ignored file for one that it may overwrite or delete.
func checkInTheWay(ctx context.Context, dir, from, tree string, skip []string) error {
	old := map[string]bool{}
	if from != "" {
		list, err := gitOutput(ctx, dir, "ls-tree", "-r", "-z", "--name-only", "--full-tree", from)
		if err != nil {
			return err
		}
		for p := range strings.SplitSeq(list, "\x00") {
			old[p] = true
		}
	}
	list, err := gitOutput(ctx, dir, "ls-files", "-z")
	if err != nil {
		return err
	}
	index := map[string][]string{} // by folded name
	for p := range strings.SplitSeq(list, "\x00") {
		index[names.Fold(p)] = append(index[names.Fold(p)], p)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	// Another spelling of a name is the same file on some disks.
	tracked := func(p string, info fs.FileInfo) bool {
		return slices.ContainsFunc(index[names.Fold(p)], func(known string) bool {
			other, err := os.Lstat(filepath.Join(dir, known))
			return err == nil && os.SameFile(info, other)
		})
	}
	for p := range strings.SplitSeq(tree, "\x00") {
		if p == "" || old[p] || slices.Contains(skip, p) || slices.Contains(index[names.Fold(p)], p) || shortNameOf(root, p) != "" {
			continue
		}
		for end := 0; end < len(p); {
			if i := strings.IndexByte(p[end+1:], '/'); i >= 0 {
				end += i + 1
			} else {
				end = len(p)
			}
			info, err := os.Lstat(filepath.Join(dir, p[:end]))
			if err != nil {
				break
			}
			if !info.IsDir() {
				if !tracked(p[:end], info) {
					return inTheWay(p[:end])
				}
				break
			}
			if end < len(p) {
				continue
			}
			err = filepath.WalkDir(filepath.Join(dir, p), func(full string, e fs.DirEntry, err error) error {
				if err != nil || e.IsDir() {
					return err
				}
				info, err := e.Info()
				if err != nil {
					return err
				}
				rel, err := filepath.Rel(dir, full)
				if err != nil {
					return err
				}
				if rel = filepath.ToSlash(rel); !tracked(rel, info) {
					return inTheWay(rel)
				}
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// gitShortNames lists the files of the last commit that Windows only reaches
// through the short name of another file.
func gitShortNames(ctx context.Context, dir string) ([]string, error) {
	if runtime.GOOS != "windows" {
		return nil, nil
	}
	list, err := gitOutput(ctx, dir, "ls-files", "-z")
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var clashes []string
	for p := range strings.SplitSeq(list, "\x00") {
		if other := shortNameOf(root, p); other != "" {
			clashes = append(clashes, p+" is the short name of "+other)
		}
	}
	return clashes, nil
}

func writeGitLeftOut(w io.Writer, s gitio.Stats) {
	if s.EmptyFolders == 1 {
		fmt.Fprintln(w, "Left out: 1 empty folder, which git cannot keep.")
	} else if s.EmptyFolders > 1 {
		fmt.Fprintf(w, "Left out: %s empty folders, which git cannot keep.\n", count(s.EmptyFolders))
	}
	listSome(w, "Left out, as this access may not read them", s.Unreadable)
	listSome(w, "Missing from the last commit, as this access may not read them", s.Missing)
	listSome(w, "Left out, as git does not allow the name", s.GitNames)
	if s.Early > 0 {
		fmt.Fprintf(w, "Dated 1970, as git has no earlier dates: %s\n", commitCount(s.Early))
	}
}

func listSome(w io.Writer, title string, lines []string) {
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(w, "%s: %s\n", title, count(len(lines)))
	for _, line := range lines[:min(len(lines), importListed)] {
		fmt.Fprintf(w, "  %s\n", oneLine(line))
	}
	if more := len(lines) - importListed; more > 0 {
		fmt.Fprintf(w, "  and %s more; --json lists them all\n", count(more))
	}
}

// Earlier Windows clients marked a tree checked even when they left out
// names that looked like drives. The repository can move to another system,
// so check unqualified receipts once there too.
func checkedTip(tip string, windowsGit bool) string {
	if windowsGit {
		return "windows:" + tip
	}
	return "portable:" + tip
}

// openExportRepo makes the repository, or checks that it is an earlier export of
// the same thing and sets opt to go on after it. It returns its last commit.
func openExportRepo(ctx context.Context, dir string, info api.DriveInfo, part string, opt *gitio.Options) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	entries = slices.DeleteFunc(entries, func(e fs.DirEntry) bool { return e.Name() == ".DS_Store" })
	if len(entries) == 0 {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		if _, err := gitOutput(ctx, dir, "init", "-q", "--template=", "-b", "main"); err != nil {
			return "", err
		}
		for key, value := range map[string]string{"bonito.drive": info.ID, "bonito.part": part, "bonito.epoch": info.Epoch} {
			if _, err := gitOutput(ctx, dir, "config", key, value); err != nil {
				return "", err
			}
		}
		return "", nil
	}
	other := fmt.Errorf("%s has other files in it. Give an empty folder, or one that bonito export --git made.", dir)
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		return "", other
	}
	get := func(key string) string {
		v, _ := gitOutput(ctx, dir, "config", "--local", "--get", key)
		return strings.TrimSuffix(v, "\n")
	}
	switch {
	case get("bonito.drive") == "":
		return "", other
	case get("bonito.drive") != info.ID || get("bonito.part") != part:
		return "", fmt.Errorf("%s is an export of another drive or folder. Give a new folder.", dir)
	case get("bonito.epoch") != info.Epoch:
		return "", fmt.Errorf("The server was restored from a backup since %s was made. Export into a new folder.", dir)
	}
	tip, err := gitOutput(ctx, dir, "rev-parse", "-q", "--verify", gitRef)
	if err != nil {
		return "", nil
	}
	tip = strings.TrimSpace(tip)
	message, err := gitOutput(ctx, dir, "log", "-1", "--format=%B", tip)
	if err != nil {
		return "", err
	}
	_, trailers := gitio.Strip(message)
	if trailers.Seq == 0 || trailers.Drive != info.ID {
		return "", fmt.Errorf("%s has commits of its own on main. Give a new folder.", dir)
	}
	if trailers.Seq > opt.UpTo {
		return "", fmt.Errorf("This export already goes up to commit %d. To export commit %d, use a new folder.", trailers.Seq, opt.UpTo)
	}
	opt.After, opt.From = trailers.Seq, tip
	// A selected part is already bound to this repository. The owner
	// still receives every change, including those outside that part.
	whole := info.Prefix == "" && info.Draft == ""
	opt.Checked = whole && get("bonito.checked") == checkedTip(tip, opt.WindowsGit)
	if opt.Checked && opt.After == opt.UpTo {
		return tip, nil
	}
	tree, err := gitOutput(ctx, dir, "ls-tree", "-r", "-z", "--full-tree", tip)
	if err != nil {
		return "", err
	}
	opt.Have = map[string]string{}
	opt.Exec = map[string]bool{}
	for line := range strings.SplitSeq(tree, "\x00") {
		meta, p, ok := strings.Cut(line, "\t")
		if f := strings.Fields(meta); ok && len(f) == 3 {
			opt.Have[p] = f[2]
			if f[0] == "100755" {
				opt.Exec[p] = true
			}
		}
	}
	if whole && !opt.Checked && len(opt.Have) > 0 {
		if opt.ContentIDs, err = exportContentIDs(ctx, dir, opt.Have); err != nil {
			return "", err
		}
	}
	return tip, nil
}

// An older client may have continued this export with less access and
// left old bytes at the same paths. Check each distinct local blob once
// before accepting a tip without a matching receipt.
func exportContentIDs(ctx context.Context, dir string, have map[string]string) (map[string]string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := gitCommand(ctx, dir, "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, gitError(err, "")
	}
	defer func() { in.Close(); cancel(); _ = cmd.Wait() }()
	blobs := catFile{ask: in, said: bufio.NewReaderSize(out, 1<<16)}
	ids := map[string]string{}
	buf := make([]byte, api.BlockSize)
	for _, id := range have {
		if _, seen := ids[id]; seen {
			continue
		}
		r, size, err := blobs.open(id)
		if err != nil {
			return nil, err
		}
		if ids[id], err = blobContentID(r, size, buf); err != nil {
			return nil, err
		}
		if err := blobs.end(r); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// blobContentID reads a blob through buf, which holds one block.
func blobContentID(r io.Reader, size int64, buf []byte) (string, error) {
	var blocks []string
	for i := range api.BlockCount(size) {
		part := buf[:api.BlockLen(size, i)]
		if _, err := io.ReadFull(r, part); err != nil {
			return "", err
		}
		blocks = append(blocks, api.HashBlock(part))
	}
	return api.ContentID(size, blocks), nil
}

// Start fast-import only after the previous commit has been checked.
// Even an empty aborted import can leave a report inside .git.
type exportPipe struct {
	cmd *exec.Cmd
	in  io.WriteCloser
}

func (p *exportPipe) Write(b []byte) (int, error) {
	if p.in == nil {
		in, err := p.cmd.StdinPipe()
		if err != nil {
			return 0, err
		}
		if err := p.cmd.Start(); err != nil {
			return 0, gitError(err, "")
		}
		p.in = in
	}
	return p.in.Write(b)
}

func fastImport(ctx context.Context, d api.Drive, dir string, opt gitio.Options) (gitio.Stats, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var said bytes.Buffer
	// A drive tells names apart that differ in case or Unicode form only, so git
	// must too while it builds the trees.
	args := []string{"-c", "core.ignorecase=false", "-c", "core.precomposeunicode=false"}
	if runtime.GOOS == "windows" {
		// Else git refuses names that Windows cannot store. The stream has none
		// that git could take for its own.
		args = append(args, "-c", "core.protectNTFS=false")
	}
	cmd := gitCommand(ctx, dir, append(args, "fast-import", "--quiet", "--done")...)
	cmd.Stderr = &said
	pipe := &exportPipe{cmd: cmd}
	out := gitio.NewWriter(pipe)
	stats, err := gitio.Export(ctx, d, out, opt)
	if err == nil {
		err = out.Close()
	}
	// Without the end of the stream git keeps what it had.
	if pipe.in == nil {
		return stats, err
	}
	pipe.in.Close()
	gitErr := cmd.Wait()
	// A failed write means git stopped, and what it said is the reason.
	if gitErr != nil && (err == nil || said.Len() > 0 && !errors.As(err, new(*api.Error))) {
		return stats, gitError(gitErr, said.String())
	}
	return stats, err
}

type exportState struct {
	Drive string  `json:"drive"`
	Part  string  `json:"folder"`
	Epoch string  `json:"epoch"`
	Seqs  []int64 `json:"seqs"` // the one being written first, then what may still be here
	Done  bool    `json:"done"`
	// Failed is a run that came to its end without some of the files.
	Failed bool `json:"failed,omitempty"`
	// Set only when a path depends on the host or on newer naming rules.
	Names string `json:"names,omitempty"`
	// A folder with pre-existing files is never ours to update or prune.
	// Leave Seqs empty so older versions also refuse an ordinary update.
	ResumeAt int64 `json:"resume_at,omitempty"`
}

type exportItem struct {
	local string // slash separated, below the folder
	entry api.Entry
}

type exportSummary struct {
	To      string        `json:"to"`
	Seq     int64         `json:"seq"`
	Files   int           `json:"files"`
	Bytes   int64         `json:"bytes"`
	Written int           `json:"written"`
	Reused  int           `json:"reused,omitempty"`
	Removed int           `json:"removed,omitempty"`
	Renamed []string      `json:"renamed,omitempty"`
	Runs    []string      `json:"may_run_on_their_own,omitempty"`
	Kept    []string      `json:"changed_here_and_kept,omitempty"`
	Failed  []importError `json:"failed,omitempty"`
	Seconds float64       `json:"seconds"`
}

// safeName is a name that this system can store.
func safeName(name, goos string) string {
	original := name
	name = strings.Map(func(r rune) rune {
		if r == 0 || r == '/' || goos == "windows" && (r < ' ' || strings.ContainsRune(`\:*?"<>|`, r)) {
			return '_'
		}
		return r
	}, name)
	low := strings.ToLower(name)
	switch {
	case name == "" || name == "." || name == "..":
		return "_"
	case low == ".git":
		// A .git folder would make git run what is in it.
		return "_" + name
	}
	if goos == "windows" {
		if trimmed := strings.TrimRight(name, ". "); trimmed != name {
			name = trimmed + strings.Repeat("_", len(name)-len(trimmed))
		}
		stem, _, _ := strings.Cut(low, ".")
		stem = strings.TrimRight(stem, " ")
		port := ""
		if strings.HasPrefix(stem, "com") || strings.HasPrefix(stem, "lpt") {
			port = stem[3:]
		}
		if stem == "con" || stem == "prn" || stem == "aux" || stem == "nul" || stem == "conin$" || stem == "conout$" ||
			utf8.RuneCountInString(port) == 1 && strings.Contains("0123456789\u00b9\u00b2\u00b3", port) {
			name = "_" + name
		}
		// Replacing punctuation can turn a regular file or a whole folder
		// into one import skips, e.g. .?note or node?modules.
		if name != original && names.Local(name) && !names.Local(original) {
			name = "_" + name
		}
	}
	return name
}

// runsAlone reports whether programs run or obey a file without being asked to,
// or a double click runs it.
func runsAlone(p string) bool {
	parts := strings.Split(strings.ToLower(p), "/")
	for _, folder := range parts[:len(parts)-1] {
		switch folder {
		case ".claude", ".codex", ".cursor", ".gemini", ".vscode", ".idea", ".zed", ".devcontainer", ".husky":
			return true
		}
	}
	switch name := parts[len(parts)-1]; name {
	case ".envrc", ".mcp.json", ".mise.toml", "mise.toml", ".autoenv", ".exrc", ".nvimrc", ".nvim.lua", ".dir-locals.el":
		return true
	default:
		switch path.Ext(name) {
		case ".command", ".tool", ".terminal", ".workflow", ".scpt", ".desktop", ".lnk", ".bat", ".cmd", ".exe", ".ps1":
			return true
		}
	}
	return false
}

// exportName leaves room for the number on disk and on re-import. Even the
// first choice may need shortening after adding a prefix such as "_" to CON.
// End a shortened stem with the number so it cannot end in a dot or space.
func exportName(safe string, n int) (local string, shortened bool) {
	if n == 1 && len(safe) <= names.MaxName {
		return safe, false
	}
	suffix := fmt.Sprintf(" (%d)", n)
	ext := path.Ext(safe)
	if ext == safe || len(safe)+len(suffix) > names.MaxName && len(ext) > 32 {
		ext = ""
	}
	stem := strings.TrimSuffix(safe, ext)
	for len(stem)+len(suffix)+len(ext) > names.MaxName {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	return stem + suffix + ext, len(safe)+len(suffix) > names.MaxName
}

// localPlan gives every entry a local path that no other entry has, also where
// case and Unicode form do not tell names apart. The same entries in the same
// order get the same paths.
func localPlan(entries []api.Entry, part, goos string) ([]exportItem, []string) {
	items, renamed, _ := planNames(entries, part, goos)
	return items, renamed
}

func planNames(entries []api.Entry, part, goos string) (items []exportItem, renamed []string, layoutID string) {
	// Old exports did not record their host, protect generated names from
	// import filters or shorten numbered names. Only portable, unshortened
	// paths can be reconstructed unambiguously without that record.
	component := func(name string) string {
		win, unix := safeName(name, "windows"), safeName(name, "linux")
		if win != unix {
			layoutID = exportLayout(goos)
		}
		if goos == "windows" {
			return win
		}
		return unix
	}
	dirs := map[string]string{part: ""} // drive folder to local path
	taken := map[string]bool{names.Fold(exportMark): true}
	layout := names.Layout{}
	for _, e := range entries {
		layout.Add(e.Path)
	}
	for _, e := range entries {
		parent, name := path.Split(e.Path)
		parent = strings.TrimSuffix(parent, "/")
		at, ok := dirs[parent]
		if !ok {
			// A parent that was not listed is kept by its parts.
			for p := range strings.SplitSeq(strings.TrimPrefix(strings.TrimPrefix(parent, part), "/"), "/") {
				at = join(at, component(p))
			}
		}
		safe := component(name)
		if strings.HasPrefix(safe, exportTemp) || layout.Head(e.Path) {
			safe = "_" + safe
		}
		local, shortened := exportName(safe, 1)
		for n := 2; taken[names.Fold(join(at, local))]; n++ {
			local, shortened = exportName(safe, n)
		}
		if shortened {
			layoutID = exportLayout(goos)
		}
		full := join(at, local)
		taken[names.Fold(full)] = true
		if local != name {
			renamed = append(renamed, e.Path+" is "+full+" here")
		}
		if e.Kind == api.Folder {
			dirs[e.Path] = full
		}
		items = append(items, exportItem{full, e})
	}
	return items, renamed, layoutID
}

func exportLayout(goos string) string {
	if goos == "windows" {
		return "windows-v2"
	}
	return "unix-v2"
}

func (s exportState) validNames() bool {
	return s.Names == "" || s.Names == exportLayout("windows") || s.Names == exportLayout("linux")
}

// A path can change owners between versions. Even a matching content ID
// could be an edit to a different file, so check before touching the tree.
func (s exportState) checkNames(layoutID string) error {
	if layoutID != "" && s.Names != layoutID {
		return errors.New("This folder may use different file names. Keep it and export into a new folder.")
	}
	return nil
}

func listAt(ctx context.Context, d api.Drive, part string, seq int64) ([]api.Entry, error) {
	var all []api.Entry
	if seq == 0 {
		return nil, nil
	}
	err := eachEntry(ctx, d, api.ListOptions{Folder: part, Recursive: true, AsOf: seq}, func(entries []api.Entry) error {
		all = append(all, entries...)
		return nil
	})
	return all, err
}

func (c *fileCall) exportFiles(ctx context.Context, d api.Drive, info api.DriveInfo, folder, part string, at int64, resume bool) error {
	start := time.Now()
	root, err := openExportFolder(folder, false)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if root != nil {
		defer root.Close()
	}
	state, earlier, err := readExportFor(root, folder, info, part, resume)
	if err != nil {
		return err
	}
	interrupted := earlier && !state.Done && !state.Failed && state.ResumeAt == 0
	seq := at
	switch {
	case resume && !earlier:
		if at == 0 {
			return Usagef("This folder has no export record. Give --at with the original commit number.")
		}
		state = exportState{Drive: info.ID, Part: part, Epoch: info.Epoch, ResumeAt: at}
	case resume:
		seq = state.ResumeAt
		if seq == 0 {
			seq = state.Seqs[0]
		}
		if at != 0 && seq != at {
			return fmt.Errorf("This folder is from commit %d. Leave out --at to resume it, or use a new folder for commit %d.", seq, at)
		}
	case seq != 0:
	case interrupted:
		seq = state.Seqs[0]
	default:
		seq = info.Seq
	}
	if seq < 0 || seq > info.Seq {
		return fmt.Errorf("The drive no longer has commit %d. Use a new folder.", seq)
	}
	if resume {
		d = exportResumeDrive{d, info.Epoch}
	}
	status := newLive(c.env.Stderr)
	defer status.stop()
	status.show(func() string { return "Looking at the drive" })
	entries, err := listAt(ctx, d, part, seq)
	if err != nil {
		return err
	}
	items, renamed, layoutID := planNames(entries, part, runtime.GOOS)
	s := &exportSummary{To: folder, Seq: seq, Renamed: renamed}

	// What an earlier export may have put here: local path to content ids.
	known := map[string][]string{}
	oldDirs := map[string]bool{}
	for _, old := range state.Seqs {
		if old == seq {
			if err := state.checkNames(layoutID); err != nil {
				return err
			}
			continue
		}
		if resume {
			continue
		}
		then, err := listAt(ctx, d, part, old)
		if api.CodeOf(err) == api.CodeNotFound {
			continue
		} else if err != nil {
			return err
		}
		was, _, oldLayout := planNames(then, part, runtime.GOOS)
		if err := state.checkNames(oldLayout); err != nil {
			return err
		}
		for _, it := range was {
			if it.entry.Kind == api.Folder {
				oldDirs[it.local] = true
			} else {
				known[it.local] = append(known[it.local], it.entry.CID)
			}
		}
	}
	// Keep an existing destination open while listing the drive. A different
	// folder may have taken its name by the time the listing finishes.
	if root == nil {
		root, err = openExportFolder(folder, true)
		if err != nil {
			return err
		}
		defer root.Close()
	} else if err := checkExportFolder(root); err != nil {
		return err
	}
	if resume && earlier {
		if err := checkExportRecord(root, state); err != nil {
			return err
		}
	}
	if interrupted && !resume {
		removeTemps(root)
	}

	now := map[string]bool{} // files of this export
	total := 0
	for _, it := range items {
		delete(oldDirs, it.local)
		if now[it.local] = it.entry.Kind == api.File; now[it.local] {
			total++
		}
	}
	for local, cids := range known {
		if now[local] || !realFolders(root, path.Dir(local)) {
			continue
		}
		info, err := root.Lstat(local)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			// It is there, but another program may hold it.
			s.Failed = append(s.Failed, importError{local, message(err)})
			continue
		}
		if err != nil || !info.Mode().IsRegular() || shortNameOf(root, local) != "" {
			continue // gone, or another file has this as its short name
		}
		cid, err := exportCID(root, folder, local, info)
		if errors.Is(err, errKept) || err == nil && !slices.Contains(cids, cid) {
			s.Kept = append(s.Kept, local)
			continue
		}
		// An unreadable file may just be busy. Keep it in the plan to try again.
		if err == nil {
			err = root.Remove(local)
		}
		if err != nil {
			s.Failed = append(s.Failed, importError{local, message(err)})
			continue
		}
		s.Removed++
	}
	for _, dir := range slices.Backward(slices.Sorted(maps.Keys(oldDirs))) {
		if realFolders(root, dir) {
			_ = root.Remove(dir) // fails if something is still in it, which then stays
		}
	}

	if !resume {
		state = exportState{Drive: info.ID, Part: part, Epoch: info.Epoch, Names: cmp.Or(layoutID, state.Names), Seqs: append([]int64{seq}, slices.DeleteFunc(state.Seqs, func(n int64) bool { return n == seq })...)}
	}
	if !resume || !earlier {
		if err := writeExport(root, state); err != nil {
			return err
		}
	}

	var exported, exportedBytes, written, finished, bytesDone atomic.Int64
	status.show(func() string {
		return fmt.Sprintf("%s of %s files, %s", count(int(finished.Load())), count(total), readable(bytesDone.Load()))
	})
	var mu sync.Mutex
	note := func(local string, err error) {
		mu.Lock()
		defer mu.Unlock()
		if errors.Is(err, errKept) {
			s.Kept = append(s.Kept, local)
		} else {
			s.Failed = append(s.Failed, importError{local, message(err)})
		}
	}
	bad := map[string]bool{}
	var send []exportItem
	for _, it := range items {
		if bad[path.Dir(it.local)] {
			if it.entry.Kind == api.Folder {
				bad[it.local] = true
			}
			note(it.local, errors.New("The folder it goes into could not be made."))
			continue
		}
		if it.entry.Kind == api.Folder {
			var err error
			if resume {
				var dir *os.Root
				if dir, err = exportSubdir(root, it.local, true); err == nil {
					dir.Close()
				}
			} else {
				err = makeFolder(root, it.local)
			}
			if err != nil {
				bad[it.local] = true
				note(it.local, err)
			}
			continue
		}
		if runsAlone(it.local) {
			s.Runs = append(s.Runs, it.local)
		}
		send = append(send, it)
	}
	big := semaphore.NewWeighted(exportBlocks)
	write := func(it exportItem, data []byte) {
		wrote, err := writeFile(ctx, d, root, folder, it, data, big, known[it.local], resume)
		switch {
		case err == nil:
			exported.Add(1)
			exportedBytes.Add(it.entry.Size)
			if wrote {
				written.Add(1)
			}
		case ctx.Err() == nil:
			note(it.local, err)
		}
		finished.Add(1)
		bytesDone.Add(it.entry.Size)
	}
	// Windows gives a long name a short one with ~ in it. Files named like that
	// go first, one at a time, so that Windows then picks another short name.
	var rest []exportItem
	for _, it := range send {
		if runtime.GOOS != "windows" || !strings.Contains(path.Base(it.local), "~") {
			rest = append(rest, it)
		} else if ctx.Err() == nil {
			write(it, nil)
		}
	}
	work := make(chan exportWork)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for w := range work {
				write(w.item, w.data)
			}
		})
	}
	sendExport(ctx, d, root, known, rest, work)
	close(work)
	wg.Wait()
	status.stop()
	if ctx.Err() != nil {
		if !resume && at != 0 {
			return Exit(ExitFailed, fmt.Errorf("Stopped at commit %d. Run the command again with --resume in place of --at and its value.", seq))
		}
		return Exit(ExitFailed, errors.New("Stopped. Run the same command again to go on."))
	}
	// A failed ordinary update need not hold the folder at this commit.
	// A resume only completes an existing record when every file matches.
	if resume {
		if err := checkExportRecord(root, state); err != nil {
			return err
		}
	}
	if !resume || state.ResumeAt == 0 && !state.Done && len(s.Failed)+len(s.Kept) == 0 {
		if len(s.Failed) == 0 {
			state.Seqs, state.Done, state.Failed, state.Names = state.Seqs[:1], true, false, layoutID
		} else {
			state.Failed = true
		}
		if err := writeExport(root, state); err != nil {
			return err
		}
	}
	s.Files, s.Bytes, s.Written = int(exported.Load()), exportedBytes.Load(), int(written.Load())
	if resume {
		s.Reused = s.Files - s.Written
	}
	s.Seconds = time.Since(start).Seconds()
	slices.Sort(s.Kept)
	if c.json {
		err = c.printJSON(s)
	} else {
		fmt.Fprintf(c.env.Stdout, "Exported %s (%s) to %s, as the drive was at commit %d.\n", fileCount(s.Files), readable(s.Bytes), oneLine(folder), s.Seq)
		if resume {
			fmt.Fprintf(c.env.Stdout, "Reused %s and wrote %s.\n", fileCount(s.Reused), fileCount(s.Written))
		}
		if s.Removed > 0 {
			fmt.Fprintf(c.env.Stdout, "Removed %s that the drive no longer had.\n", fileCount(s.Removed))
		}
		listSome(c.env.Stdout, "Under another name", s.Renamed)
		listSome(c.env.Stdout, "Programs may run these on their own, so look at them before you work in this folder", s.Runs)
		listSome(c.env.Stdout, "Changed here, so left as they are", s.Kept)
		lines := make([]string, len(s.Failed))
		for i, f := range s.Failed {
			lines[i] = f.Path + ": " + f.Error
		}
		listSome(c.env.Stdout, "Not exported", lines)
	}
	if err == nil && len(s.Failed)+len(s.Kept) > 0 {
		err = Exit(ExitFailed, nil)
	}
	if err == nil && !c.json && !resume && at == 0 && s.Seq < info.Seq {
		fmt.Fprintf(c.env.Stderr, "Finished the interrupted export at commit %d. The drive had reached commit %d. Run the same command again to include newer changes.\n", s.Seq, info.Seq)
	}
	return err
}

// A shared prefix alone does not identify a partial download. Match only
// the names produced by exportTemp + api.NewKey() (26 base32 characters).
var exportTempName = regexp.MustCompile("^" + regexp.QuoteMeta(exportTemp) + "[A-Z2-7]{26}$")

func isExportTemp(e fs.DirEntry) bool {
	return e.Type().IsRegular() && exportTempName.MatchString(e.Name())
}

// readExport says what an earlier export left in the folder, and refuses a folder
// with anything else in it.
func readExport(folder string, info api.DriveInfo, part string) (exportState, bool, error) {
	root, err := openExportFolder(folder, false)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return exportState{}, false, err
	}
	if root != nil {
		defer root.Close()
	}
	return readExportFor(root, folder, info, part, false)
}

func readExportFor(root *os.Root, folder string, info api.DriveInfo, part string, resume bool) (state exportState, earlier bool, err error) {
	if root == nil {
		return state, false, nil
	}
	mark := filepath.Join(folder, exportMark)
	st, err := root.Lstat(exportMark)
	if errors.Is(err, fs.ErrNotExist) {
		if resume {
			return state, false, nil
		}
		entries, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			return state, false, err
		}
		for _, e := range entries {
			if e.Name() != ".DS_Store" && !isExportTemp(e) {
				return state, false, fmt.Errorf("%s has other files in it. Give an empty or new folder. To fill missing files from commit N, use --resume --at N.", folder)
			}
		}
		return state, false, nil
	}
	if err != nil {
		return state, false, err
	}
	if !st.Mode().IsRegular() || resume && st.Size() > exportRecordLimit {
		return state, false, fmt.Errorf("%s is not a regular export record. Give a new folder.", mark)
	}
	data, err := root.ReadFile(exportMark)
	if err != nil {
		return state, false, err
	}
	if json.Unmarshal(data, &state) != nil || !state.validSeqs() {
		return state, false, fmt.Errorf("%s is damaged. Give a new folder.", mark)
	}
	switch {
	case state.Drive != info.ID || state.Part != part:
		return state, false, fmt.Errorf("%s is an export of another drive or folder. Give a new folder.", folder)
	case state.Epoch != info.Epoch:
		return state, false, fmt.Errorf("The server was restored from a backup since %s was made. Export into a new folder.", folder)
	}
	if state.ResumeAt != 0 && !resume {
		return state, false, fmt.Errorf("This folder is pinned to commit %d. Use --resume to fill missing files or choose a new folder.", state.ResumeAt)
	}
	if resume {
		want, _ := json.Marshal(state)
		if st.Mode()&0o111 != 0 || !bytes.Equal(data, want) {
			return state, false, fmt.Errorf("%s has been changed. Give a new folder.", mark)
		}
	}
	return state, true, nil
}

func (s exportState) validSeqs() bool {
	if !s.validNames() || s.ResumeAt != 0 && s.Names != "" {
		return false
	}
	if s.ResumeAt != 0 {
		return s.ResumeAt > 0 && s.Seqs == nil && !s.Done && !s.Failed
	}
	if len(s.Seqs) == 0 || s.Done && (s.Failed || len(s.Seqs) != 1) {
		return false
	}
	seen := map[int64]bool{}
	for _, seq := range s.Seqs {
		if seq < 0 || seen[seq] {
			return false
		}
		seen[seq] = true
	}
	return true
}

const exportRecordLimit = 64 << 10 // room for a JSON-escaped drive path and earlier commits

var exportDriveID = regexp.MustCompile(`^(drv|dft)_[a-z2-7]{16}$`)
var exportEpoch = regexp.MustCompile(`^[0-9a-f]{16}$`)

// Only leave out the exact format writeExport produces. Extra fields or
// edits may be user data. For another drive, check the store's ID formats
// since we cannot compare with that drive directly.
func isExportMarker(file string, dest api.DriveInfo) bool {
	f, err := openRegular(file)
	if err != nil {
		return false
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.Mode()&0o111 != 0 {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(f, exportRecordLimit+1))
	if err != nil || len(data) > exportRecordLimit {
		return false
	}
	var s exportState
	if json.Unmarshal(data, &s) != nil || s.Epoch == "" || !s.validSeqs() {
		return false
	}
	if (s.Drive != dest.ID || s.Epoch != dest.Epoch) && (!exportDriveID.MatchString(s.Drive) || !exportEpoch.MatchString(s.Epoch)) {
		return false
	}
	if p, err := drivePath(s.Part); err != nil || p != s.Part {
		return false
	}
	want, err := json.Marshal(s)
	return err == nil && bytes.Equal(data, want)
}

func writeExport(root *os.Root, state exportState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp := exportTemp + api.NewKey()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err == nil && state.ResumeAt != 0 {
		// This folder was unmarked. Never displace a record that arrived meanwhile.
		defer root.Remove(tmp)
		return root.Link(tmp, exportMark)
	}
	if err == nil {
		err = root.Rename(tmp, exportMark)
	}
	if err != nil {
		_ = root.Remove(tmp)
	}
	return err
}

// removeTemps takes away what a run that was killed left half written.
func removeTemps(root *os.Root) {
	_ = fs.WalkDir(root.FS(), ".", func(p string, e fs.DirEntry, err error) error {
		if err == nil && isExportTemp(e) {
			_ = root.Remove(p)
		}
		return nil
	})
}

// realFolders reports whether dir and everything above it below the root is a
// folder and not a link.
func realFolders(root *os.Root, dir string) bool {
	if dir == "." || dir == "" {
		return true
	}
	if !realFolders(root, path.Dir(dir)) {
		return false
	}
	info, err := root.Lstat(dir)
	return err == nil && info.IsDir()
}

// makeFolder makes a folder whose parent is known to be a real one.
func makeFolder(root *os.Root, dir string) error {
	info, err := root.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return root.Mkdir(dir, 0o755)
	case err != nil:
		return err
	case !info.IsDir():
		return errors.New("Something that is not a folder is there.")
	}
	return shortNameTaken(root, dir)
}

// shortNameOf returns the file or folder that local, or a folder above it, only
// reaches by the short name Windows gave it, such as LONGFI~1.TXT, or "".
func shortNameOf(root *os.Root, local string) string {
	if runtime.GOOS != "windows" || !strings.Contains(local, "~") {
		return ""
	}
	dir := "."
	for name := range strings.SplitSeq(local, "/") {
		at := path.Join(dir, name)
		if strings.Contains(name, "~") {
			there, err := root.Lstat(at)
			if err != nil {
				return ""
			}
			entries, err := fs.ReadDir(root.FS(), dir)
			if err != nil || slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return strings.EqualFold(e.Name(), name) }) {
				dir = at
				continue
			}
			for _, e := range entries {
				if info, err := root.Lstat(path.Join(dir, e.Name())); err == nil && os.SameFile(there, info) {
					return path.Join(dir, e.Name())
				}
			}
			return "another file"
		}
		dir = at
	}
	return ""
}

// shortNameTaken is the error for a name that would be written into another file.
func shortNameTaken(root *os.Root, local string) error {
	if other := shortNameOf(root, local); other != "" {
		return fmt.Errorf("Windows uses this name as the short name of %s here.", oneLine(other))
	}
	return nil
}

var errKept = errors.New("changed here")

// exportCID checks that the file we are about to replace or remove is still
// the one we read. A save can finish while we hash a large file.
func exportCID(root *os.Root, _ string, local string, info fs.FileInfo) (string, error) {
	f, err := root.Open(local)
	if err != nil {
		return "", err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		return "", errKept
	}
	buf := make([]byte, min(info.Size(), api.BlockSize))
	var blocks []string
	for i := range api.BlockCount(info.Size()) {
		b := buf[:api.BlockLen(info.Size(), i)]
		if _, err := io.ReadFull(f, b); err != nil {
			return "", err
		}
		blocks = append(blocks, api.HashBlock(b))
	}
	again, err := root.Lstat(local)
	if err != nil {
		return "", err
	}
	if !os.SameFile(info, again) || again.Size() != info.Size() || !again.ModTime().Equal(info.ModTime()) {
		return "", errKept
	}
	return api.ContentID(info.Size(), blocks), nil
}

// exportTarget returns the file if it already has the requested content,
// nil if we can write it, and errKept for a local edit.
func exportTarget(root *os.Root, folder string, it exportItem, ours []string) (fs.FileInfo, error) {
	info, err := root.Lstat(it.local)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := shortNameTaken(root, it.local); err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("Something that is not a file is there.")
	}
	if len(ours) == 0 && info.Size() != it.entry.Size {
		return nil, errKept
	}
	cid, err := exportCID(root, folder, it.local, info)
	if err != nil {
		return nil, err
	}
	if cid == it.entry.CID {
		return info, nil
	}
	if !slices.Contains(ours, cid) {
		return nil, errKept
	}
	return nil, nil
}

// exportContent waits until big has room for as many blocks as Stream has in
// flight. A file with one block needs none.
func exportContent(ctx context.Context, r *api.Reader, big *semaphore.Weighted, w io.Writer) error {
	if r.Entry.Size > api.BlockSize {
		slots := min(api.BlockCount(r.Entry.Size), 6)
		if err := big.Acquire(ctx, slots); err != nil {
			return err
		}
		defer big.Release(slots)
	}
	return client.Stream(ctx, r, 0, r.Entry.Size, w)
}

// writeFile puts one file in place under a temporary name first. A file that is
// there already is only replaced if an earlier export put it there. data is the
// checked content, or nil to ask for it. big has room for the blocks of files with
// more than one.
func writeFile(ctx context.Context, d api.Drive, root *os.Root, folder string, it exportItem, data []byte, big *semaphore.Weighted, ours []string, resume bool) (bool, error) {
	e := it.entry
	if resume && path.Dir(it.local) != "." {
		// Keep a handle to the actual directory throughout the download.
		dir, err := exportSubdir(root, path.Dir(it.local), false)
		if err != nil {
			return false, err
		}
		defer dir.Close()
		root = dir
		it.local = path.Base(it.local)
	}
	mode := fs.FileMode(0o644)
	if e.Exec {
		mode = 0o755
	}
	info, err := exportTarget(root, folder, it, ours)
	if err != nil {
		return false, err
	}
	if info != nil {
		if resume {
			return false, nil
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o111 != mode&0o111 {
			if err := root.Chmod(it.local, mode); err != nil {
				return false, err
			}
		}
		return false, root.Chtimes(it.local, time.Time{}, e.ModTime)
	}
	var r *api.Reader
	if data == nil {
		r, err = api.OpenFile(ctx, d, e.ID, e.Rev)
		if err != nil {
			return false, err
		}
		if resume && (r.Entry.ID != e.ID || r.Entry.Rev != e.Rev || r.Entry.Size != e.Size || api.ContentID(e.Size, r.Blocks) != e.CID) {
			return false, errors.New("The file no longer matches the requested commit.")
		}
	}
	tmp := path.Join(path.Dir(it.local), exportTemp+api.NewKey())
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return false, err
	}
	created, err := f.Stat()
	if err != nil {
		f.Close()
		return false, err
	}
	// The name can be reused during a long download. Never set the time
	// on a replacement, publish it, or remove it during cleanup.
	ourTemp := func() bool {
		now, err := root.Lstat(tmp)
		return err == nil && now.Mode().IsRegular() && os.SameFile(created, now)
	}
	defer func() {
		if ourTemp() {
			_ = root.Remove(tmp)
		}
	}()
	if r == nil {
		_, err = f.Write(data)
	} else {
		err = exportContent(ctx, r, big, f)
		if err == nil && r.Entry.Size != e.Size {
			err = io.ErrUnexpectedEOF
		}
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if resume {
		if err := checkExportFolder(root); err != nil {
			return false, err
		}
	}
	if !ourTemp() {
		return false, errors.New("The temporary file was moved or replaced during the export.")
	}
	if err := root.Chtimes(tmp, time.Time{}, e.ModTime); err != nil {
		return false, err
	}
	if resume {
		// Link is atomic and cannot replace a file that arrived during the read.
		err = root.Link(tmp, it.local)
		if !errors.Is(err, fs.ErrExist) {
			return err == nil, err
		}
		if info, err := exportTarget(root, folder, it, nil); info != nil || err != nil {
			return false, err
		}
		return false, errKept
	}
	// Someone may have saved the file here while the new one was on its way.
	_, err = exportTarget(root, folder, it, ours)
	if err == nil {
		err = root.Rename(tmp, it.local)
	}
	return err == nil, err
}
