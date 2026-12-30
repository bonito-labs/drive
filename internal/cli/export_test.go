package cli

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/gitio"
	"github.com/bonito-labs/drive/internal/store"
)

func needGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

// A slow export reports progress on stderr even when all went well.
// Reject warnings and errors, including those mixed in with progress.
func onlyGitProgress(stderr string) bool {
	for line := range strings.Lines(stderr) {
		if line == "Checking the export folder\n" {
			continue
		}
		digits, ok := strings.CutSuffix(line, " commits written\n")
		n, err := strconv.Atoi(strings.ReplaceAll(digits, ",", ""))
		if !ok || err != nil || n < 0 || digits != count(n) {
			return false
		}
	}
	return true
}

func TestOnlyGitProgress(t *testing.T) {
	for _, good := range []string{"", "4 commits written\n", "Checking the export folder\n0 commits written\n1,200 commits written\n"} {
		if !onlyGitProgress(good) {
			t.Errorf("unexpected diagnostic in %q", good)
		}
	}
	for _, bad := range []string{"warning\n", "4 commits written\nwarning\n", "4 commits written", "4,2 commits written\n"} {
		if onlyGitProgress(bad) {
			t.Errorf("ignored diagnostic in %q", bad)
		}
	}
}

func gitRun(t *testing.T, repo string, args ...string) string {
	t.Helper()
	all := append([]string{"-C", repo, "-c", "user.name=Ann Person", "-c", "user.email=ann@example.com", "-c", "commit.gpgsign=false"}, args...)
	out, err := exec.Command("git", all...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v: %s", args, err, out)
	}
	return string(out)
}

// gitTrees gives, for each commit of main by its number on the drive, its files.
func gitTrees(t *testing.T, repo string) (seqs []int64, trees map[int64]string) {
	t.Helper()
	trees = map[int64]string{}
	out := gitRun(t, repo, "log", "--reverse", "-z", "--format=%H%n%B", "main")
	for _, line := range strings.Split(strings.Trim(out, "\x00"), "\x00") {
		id, message, _ := strings.Cut(line, "\n")
		_, trailers := gitio.Strip(message)
		seq := trailers.Seq
		if seq == 0 {
			t.Fatalf("commit %s has no number: %q", id, message)
		}
		seqs = append(seqs, seq)
		var files []string
		for entry := range strings.SplitSeq(gitRun(t, repo, "ls-tree", "-r", "-z", "--full-tree", id), "\x00") {
			meta, p, ok := strings.Cut(entry, "\t")
			if ok {
				f := strings.Fields(meta)
				files = append(files, fmt.Sprintf("%s %s %q", f[0], f[2], p))
			}
		}
		slices.Sort(files)
		trees[seq] = strings.Join(files, "\n")
	}
	return seqs, trees
}

// driveTree is what git should hold for the drive as it was after seq. whole
// reads the content; hidden has the lines of versions that d may not read now,
// which an export has only if it was made while they could be read.
func driveTree(t *testing.T, d, whole api.Drive, part string, seq int64) (tree string, hidden map[string]bool) {
	t.Helper()
	hidden = map[string]bool{}
	entries, err := listAt(context.Background(), d, part, seq)
	if api.CodeOf(err) == api.CodeNotFound {
		return "", hidden
	} else if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, e := range entries {
		if e.Kind != api.File {
			continue
		}
		data, err := apitest.ReadAll(context.Background(), whole, e.ID, e.Rev)
		if err != nil {
			t.Fatal(err)
		}
		mode := "100644"
		if e.Exec {
			mode = "100755"
		}
		p := e.Path
		if part != "" {
			p = strings.TrimPrefix(p, part+"/")
		}
		line := fmt.Sprintf("%s %x %q", mode, sha1.Sum(append(fmt.Appendf(nil, "blob %d\x00", len(data)), data...)), p)
		if _, err := d.Manifest(context.Background(), e.ID, e.Rev); err != nil {
			hidden[line] = true
		}
		files = append(files, line)
	}
	slices.Sort(files)
	return strings.Join(files, "\n"), hidden
}

// same compares a tree of git with what the drive had.
func same(got, want string, hidden map[string]bool) bool {
	have := map[string]bool{}
	for line := range strings.SplitSeq(got, "\n") {
		have[line] = true
	}
	for line := range strings.SplitSeq(want, "\n") {
		if !have[line] && !hidden[line] {
			return false
		}
		delete(have, line)
	}
	delete(have, "")
	return len(have) == 0
}

func checkTrees(t *testing.T, repo string, d, whole api.Drive, part string, last int64) {
	t.Helper()
	seqs, trees := gitTrees(t, repo)
	if !slices.IsSorted(seqs) || len(slices.Compact(slices.Clone(seqs))) != len(seqs) {
		t.Fatalf("commits out of order: %v", seqs)
	}
	now := ""
	for seq := int64(1); seq <= last; seq++ {
		if tree, ok := trees[seq]; ok {
			now = tree
		}
		if want, hidden := driveTree(t, d, whole, part, seq); !same(now, want, hidden) {
			page, _ := d.Changes(context.Background(), seq-1, 1)
			var did []string
			for _, c := range page.Changes {
				did = append(did, fmt.Sprintf("%s %s %s from %q to %q", c.Kind, c.Entry.Kind, c.Entry.ID, c.From, c.Entry.Path))
			}
			t.Fatalf("after commit %d git has\n%s\nand the drive had\n%s\n%s", seq, now, want, strings.Join(did, "\n"))
		}
	}
}

// days makes commits of every kind at random, several operations in each.
type days struct {
	t   *testing.T
	rng *rand.Rand
	d   api.Drive
}

var dayNames = func() []string {
	names := []string{"a", "b", "c", "sub", "x y", `q"uote`, `back\slash`, "éé", "-dash", " lead"}
	if runtime.GOOS == "windows" {
		names[5], names[6] = "q'uote", "back_slash" // the files are compared too
	}
	return names
}()

func (r *days) path() string {
	parts := make([]string, 1+r.rng.IntN(3))
	for i := range parts {
		parts[i] = dayNames[r.rng.IntN(len(dayNames))]
	}
	return strings.Join(parts, "/")
}

func (r *days) content() *api.Content {
	text := []byte(fmt.Sprintf("v%d\n", r.rng.IntN(12)))
	return &api.Content{Size: int64(len(text)), Inline: text}
}

func (r *days) op(now, gone []api.Entry, seq int64) []api.Op {
	pick := func(from []api.Entry) (api.Entry, bool) {
		if len(from) == 0 {
			return api.Entry{}, false
		}
		return from[r.rng.IntN(len(from))], true
	}
	e, ok := pick(now)
	base := e.Rev
	switch k := r.rng.IntN(12); {
	case k < 3 || !ok:
		return []api.Op{{Kind: api.OpPut, Path: r.path(), Content: r.content(), Exec: r.rng.IntN(5) == 0}}
	case k == 3 && e.Kind == api.File:
		return []api.Op{{Kind: api.OpPut, ID: e.ID, Base: base, Content: r.content(), Exec: r.rng.IntN(3) == 0}}
	case k <= 5:
		return []api.Op{{Kind: api.OpMove, ID: e.ID, Base: base, To: r.path()}}
	case k == 6:
		other, _ := pick(now)
		return []api.Op{{Kind: api.OpMove, ID: e.ID, Base: base, To: "swap"}, {Kind: api.OpMove, ID: other.ID, Base: other.Rev, To: e.Path},
			{Kind: api.OpMove, ID: e.ID, Base: base, To: other.Path}}
	case k == 7:
		if e.Kind == api.Folder {
			base = seq
		}
		return []api.Op{{Kind: api.OpDelete, ID: e.ID, Base: base}}
	case k == 8 || k == 9:
		if old, ok := pick(gone); ok {
			op := api.Op{Kind: api.OpRestore, ID: old.ID, Base: old.Rev}
			if r.rng.IntN(2) == 0 {
				op.To = r.path()
			}
			return []api.Op{op}
		}
		return []api.Op{{Kind: api.OpMkdir, Path: r.path()}}
	case k == 10:
		// A folder is moved, and then another is moved into it.
		other, _ := pick(now)
		return []api.Op{{Kind: api.OpMove, ID: e.ID, Base: base, To: "moved"}, {Kind: api.OpMove, ID: other.ID, Base: other.Rev, To: "moved/in"}}
	default:
		p := r.path()
		return []api.Op{{Kind: api.OpPut, Path: p, Content: r.content()}, {Kind: api.OpMove, Path: p, To: r.path()}}
	}
}

func (r *days) run(commits int) {
	ctx := context.Background()
	for range commits {
		info, err := r.d.Info(ctx)
		if err != nil {
			r.t.Fatal(err)
		}
		now, err := listAt(ctx, r.d, info.Prefix, info.Seq)
		if err != nil && api.CodeOf(err) != api.CodeNotFound {
			r.t.Fatal(err)
		}
		gone, err := r.d.List(ctx, api.ListOptions{Deleted: true})
		if err != nil {
			r.t.Fatal(err)
		}
		var ops []api.Op
		// Operations that the drive refuses are left out, one more at a time.
		for range 1 + r.rng.IntN(6) {
			more := append(slices.Clone(ops), r.op(now, gone.Entries, info.Seq)...)
			if r.try(more, false) {
				ops = more
			}
		}
		if len(ops) > 0 {
			r.try(ops, true)
		}
	}
}

// try commits, or with keep false only finds out whether it would be accepted.
func (r *days) try(ops []api.Op, keep bool) bool {
	if !keep {
		ops = append(slices.Clone(ops), api.Op{Kind: "stop here"})
	}
	_, err := r.d.Commit(context.Background(), api.CommitRequest{Key: api.NewKey(), Ops: ops, Message: fmt.Sprintf("day\n\nmore %d", r.rng.IntN(100))})
	if keep {
		if err != nil {
			r.t.Fatal(err)
		}
		return true
	}
	refusal, ok := err.(*api.Error)
	return ok && refusal.Op == len(ops)-1
}

func TestExportGitRandomDays(t *testing.T) {
	needGit(t)
	seeds := []uint64{1, 2, 3, 4, 5, 6}
	if testing.Short() {
		seeds = seeds[:1]
	}
	if n, err := strconv.Atoi(os.Getenv("EXPORT_SEEDS")); err == nil {
		for i := range n {
			seeds = append(seeds, uint64(100+i))
		}
	}
	for _, seed := range seeds {
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			t.Logf("seed %d", seed)
			r := newRig(t)
			clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			r.mem.SetClock(func() time.Time { clock = clock.Add(time.Hour); return clock })
			w := &days{t: t, rng: rand.New(rand.NewPCG(seed, 7)), d: r.seed}
			w.run(40)
			whole := r.drive
			scoped := r.mem.Open(apitest.Grant{Actor: api.Actor{User: "u9", Name: "Sam"}, Prefix: "sub"})
			exports := []struct {
				name, part string
				d          api.Drive
				args       []string
			}{
				{"all", "", whole, nil},
				{"part", "sub", whole, []string{"x/sub"}},
				{"scoped", "", scoped, nil},
			}
			dirs := map[string]string{}
			for round := range 2 {
				for _, e := range exports {
					if e.part != "" {
						if at, err := whole.Stat(t.Context(), e.part); err != nil || at.Kind != api.Folder {
							continue
						}
					}
					if dirs[e.name] == "" {
						dirs[e.name] = filepath.Join(t.TempDir(), "repo")
					}
					r.drive = e.d
					status, out, errOut := r.cli("", append([]string{"export", "--git", dirs[e.name]}, e.args...)...)
					if status != 0 || !onlyGitProgress(errOut) {
						t.Fatalf("seed %d, %s, round %d: %d %q %q", seed, e.name, round, status, out, errOut)
					}
					checkTrees(t, dirs[e.name], e.d, whole, e.part, r.seq())
					if left := gitRun(t, dirs[e.name], "status", "--porcelain"); left != "" {
						t.Errorf("seed %d, %s: the files do not match the last commit:\n%s", seed, e.name, left)
					}
					gitRun(t, dirs[e.name], "fsck", "--strict")
				}
				w.run(15)
			}
		})
	}
}

// The server's own store tells apart more than the fake does: several changes of
// one entry in a commit, and what a caller with one folder may see.
func TestExportGitRealStore(t *testing.T) {
	needGit(t)
	seeds := uint64(2)
	if testing.Short() {
		seeds = 1
	}
	for seed := range seeds {
		s, err := store.Open(t.TempDir(), store.Options{Name: "test", Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { s.Close() })
		owner, err := s.Setup(t.Context(), "Ann", "laptop")
		if err != nil {
			t.Fatal(err)
		}
		account, err := s.Account(owner.Secret, "")
		if err != nil {
			t.Fatal(err)
		}
		info, err := account.CreateDrive(t.Context(), "real")
		if err != nil {
			t.Fatal(err)
		}
		d, err := account.Open(t.Context(), info.ID)
		if err != nil {
			t.Fatal(err)
		}
		r := newRig(t)
		r.drive, r.seed = d, d
		t.Logf("seed %d", seed)
		w := &days{t: t, rng: rand.New(rand.NewPCG(seed, 11)), d: d}
		if _, err := d.Commit(t.Context(), api.CommitRequest{Key: "sub", Ops: []api.Op{{Kind: api.OpMkdir, Path: "sub"}}}); err != nil {
			t.Fatal(err)
		}
		w.run(30)
		exports := map[string]api.Drive{"": d}
		if at, err := d.Stat(t.Context(), "sub"); err == nil && at.Kind == api.Folder {
			token, err := account.CreateToken(t.Context(), api.TokenRequest{Label: "bot", Kind: api.AgentToken, Grants: []api.Grant{{Drive: info.ID, Folder: "sub", Write: true}}})
			if err != nil {
				t.Fatal(err)
			}
			bot, err := s.Account(token.Secret, "")
			if err != nil {
				t.Fatal(err)
			}
			if exports["scoped"], err = bot.Open(t.Context(), info.ID); err != nil {
				t.Fatal(err)
			}
		}
		dirs := map[string]string{}
		for range 2 {
			for name, as := range exports {
				if _, err := as.Info(t.Context()); err != nil {
					t.Fatal(err)
				}
				if dirs[name] == "" {
					dirs[name] = filepath.Join(t.TempDir(), "repo")
				}
				r.drive = as
				if status, out, errOut := r.cli("", "export", "--git", dirs[name]); status != 0 {
					t.Fatalf("seed %d, %q: %d %q %q", seed, name, status, out, errOut)
				}
				last := r.seq()
				checkTrees(t, dirs[name], as, d, "", last)
			}
			w.run(15)
		}
		if seqs, _ := gitTrees(t, dirs[""]); len(seqs) < 25 {
			t.Errorf("seed %d: only %d commits were made", seed, len(seqs))
		}
	}
}

// Someone on another system can use names that Windows has no files for.
func TestExportGitNamesThatWindowsRefuses(t *testing.T) {
	needGit(t)
	r := newRig(t)
	names := []string{`a/back\slash`, "a/fine.txt", "aux", "dots.", `q` + "\"" + `uote`, "what: now?.md"}
	dir := filepath.Join(t.TempDir(), "repo")
	for i, name := range names {
		content := &api.Content{Size: 1, Inline: []byte("x")}
		if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: name, Ops: []api.Op{{Kind: api.OpPut, Path: name, Content: content}}}); err != nil {
			t.Fatal(err)
		}
		// Git has no files for them on Windows, which is said each time.
		want := 0
		if runtime.GOOS == "windows" {
			want = ExitFailed
		}
		if status, out, errOut := r.cli("", "export", "--git", dir); status != want || (status != 0) != strings.Contains(errOut, "left as they are") {
			t.Fatalf("%q: %d %q %q", name, status, out, errOut)
		}
		tree := strings.Split(strings.Trim(gitRun(t, dir, "ls-tree", "-r", "-z", "--name-only", "main"), "\x00"), "\x00")
		if !slices.Equal(tree, names[:i+1]) {
			t.Fatalf("git has %q, want %q", tree, names[:i+1])
		}
	}
}

// A file changed in the folder keeps the others from being brought up to date,
// until it is out of the way.
func TestExportGitFilesLeftBehind(t *testing.T) {
	needGit(t)
	r := newRig(t)
	r.write("a", "1")
	r.write("b", "1")
	dir := filepath.Join(t.TempDir(), "repo")
	export := func() (int, gitSummary, string) {
		t.Helper()
		status, out, errOut := r.cli("", "export", "--json", "--git", dir)
		var s gitSummary
		if err := json.Unmarshal([]byte(out), &s); err != nil {
			t.Fatalf("%d %q %q", status, out, errOut)
		}
		return status, s, errOut
	}
	if status, s, errOut := export(); status != 0 || s.Behind != "" {
		t.Fatalf("first: %d %+v %q", status, s, errOut)
	}
	mine := filepath.Join(dir, "a")
	if err := os.WriteFile(mine, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.write("a", "2")
	r.write("b", "2")
	for _, commits := range []int{2, 0} { // also when nothing is new
		status, s, errOut := export()
		if status != ExitFailed || s.Commits != commits || s.Behind == "" || !strings.Contains(errOut, "left as they are") {
			t.Fatalf("a file was changed: %d %+v %q", status, s, errOut)
		}
		if got, _ := os.ReadFile(mine); string(got) != "mine" {
			t.Fatalf("the change is gone: %q", got)
		}
	}
	if err := os.Remove(mine); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "checkout-index", "a")
	for range 2 {
		if status, s, errOut := export(); status != 0 || s.Behind != "" || !onlyGitProgress(errOut) {
			t.Fatalf("out of the way: %d %+v %q", status, s, errOut)
		}
	}
	for _, name := range []string{"a", "b"} {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != "2" {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

// Git for Windows stops at 260 characters unless it is told not to.
func TestExportGitLongPath(t *testing.T) {
	needGit(t)
	r := newRig(t)
	long := strings.Repeat(strings.Repeat("n", 60)+"/", 5) + "a.txt"
	content := &api.Content{Size: 1, Inline: []byte("x")}
	if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: "1", Ops: []api.Op{{Kind: api.OpPut, Path: long, Content: content}}}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "repo")
	if status, out, errOut := r.cli("", "export", "--git", dir); status != 0 || !onlyGitProgress(errOut) {
		t.Fatalf("%d %q %q", status, out, errOut)
	}
	if got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(long))); err != nil || string(got) != "x" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestExportGitSaysWhoAndWhen(t *testing.T) {
	needGit(t)
	r := newRig(t)
	bot := r.mem.Open(apitest.Grant{Actor: api.Actor{User: "u1", Name: "Ann", Label: "Claude Code on studio", Kind: api.AgentToken}})
	content := &api.Content{Size: 1, Inline: []byte("x")}
	if _, err := bot.Commit(t.Context(), api.CommitRequest{Key: "1", Session: "s 9", Message: "Fix it", Ops: []api.Op{{Kind: api.OpPut, Path: "a", Content: content}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: "2", Ops: []api.Op{{Kind: api.OpMkdir, Path: "empty/er"}}}); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(t.TempDir(), "repo")
	status, out, errOut := r.cli("", "export", "--git", repo)
	if status != 0 || !strings.Contains(out, "Added 2 commits") || !strings.Contains(out, "2 empty folders") {
		t.Fatalf("%d %q %q", status, out, errOut)
	}
	got := gitRun(t, repo, "log", "--reverse", "-1", "--skip=1", "--format=%an <%ae>|%B")
	log := gitRun(t, repo, "log", "--format=%an <%ae>|%B|")
	if !strings.Contains(log, "Ann (Claude Code on studio) <u1@bonito>|Fix it\n\nBonito-Commit: 1\nBonito-Drive: drv_mem\nBonito-User: u1\nBonito-Session: s 9\n") {
		t.Errorf("%q %q", got, log)
	}
	if status, out, _ := r.cli("", "export", "--git", repo); status != 0 || !strings.Contains(out, "Added 0 commits") {
		t.Errorf("again: %d %q", status, out)
	}
	gitRun(t, repo, "commit", "-q", "--allow-empty", "-m", "mine")
	if status, _, errOut := r.cli("", "export", "--git", repo); status == 0 || !strings.Contains(errOut, "commits of its own") {
		t.Errorf("over a commit of mine: %d %q", status, errOut)
	}
	none := filepath.Join(t.TempDir(), "none")
	if status, _, _ := r.cli("", "export", "--git", none, "x/nowhere"); status != ExitNotFound {
		t.Errorf("a folder that never was: %d", status)
	}
	if _, err := os.Stat(none); !os.IsNotExist(err) {
		t.Errorf("a repository was made for it: %v", err)
	}
	status, stream, _ := r.cli("", "export", "--git", "-")
	if status != 0 || !strings.HasPrefix(stream, "feature done\n") || !strings.HasSuffix(stream, "done\n") {
		t.Errorf("stream: %d %q", status, stream)
	}
}

func TestExportFiles(t *testing.T) {
	r := newRig(t)
	big := strings.Repeat("0123456789", api.BlockSize/10+100)
	r.write("docs/a.txt", "one")
	r.write("docs/deep/er/big", big)
	r.write("top", "t")
	if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: "m", Ops: []api.Op{{Kind: api.OpMkdir, Path: "docs/hollow"}}}); err != nil {
		t.Fatal(err)
	}
	first := r.seq()
	out := filepath.Join(t.TempDir(), "out")
	read := func(p string) string {
		data, err := os.ReadFile(filepath.Join(out, p))
		if err != nil {
			return "missing"
		}
		return string(data)
	}
	export := func(args ...string) (int, exportSummary) {
		t.Helper()
		status, got, errOut := r.cli("", append([]string{"export", "--json"}, args...)...)
		var s exportSummary
		if err := json.Unmarshal([]byte(got), &s); err != nil {
			t.Fatalf("%d %q %q", status, got, errOut)
		}
		return status, s
	}
	status, s := export(out)
	if status != 0 || s.Files != 3 || s.Written != 3 || read("docs/a.txt") != "one" || read("docs/deep/er/big") != big {
		t.Fatalf("first: %d %+v", status, s)
	}
	if info, err := os.Stat(filepath.Join(out, "docs/hollow")); err != nil || !info.IsDir() {
		t.Errorf("empty folder: %v", err)
	}
	e, _ := r.seed.Stat(t.Context(), "top")
	if info, err := os.Stat(filepath.Join(out, "top")); err != nil || !info.ModTime().Equal(e.ModTime) {
		t.Errorf("time: %v %v", info.ModTime(), e.ModTime)
	}

	// Stopped half way: one file is gone and the folder says it is not done.
	if err := os.Remove(filepath.Join(out, "top")); err != nil {
		t.Fatal(err)
	}
	mark, _ := os.ReadFile(filepath.Join(out, exportMark))
	if err := os.WriteFile(filepath.Join(out, exportMark), []byte(strings.Replace(string(mark), `"done":true`, `"done":false`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	r.write("docs/a.txt", "two")
	left := filepath.Join(out, "docs", exportTemp+api.NewKey())
	if err := os.WriteFile(left, []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}
	status, s = export(out)
	if status != 0 || s.Seq != first || s.Written != 1 || read("top") != "t" || read("docs/a.txt") != "one" {
		t.Fatalf("resume: %d %+v", status, s)
	}

	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Errorf("a half written file stayed: %v", err)
	}

	// An update follows the drive, but not over what was changed here.
	if err := os.WriteFile(filepath.Join(out, "top"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.write("top", "theirs")
	if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: "d", Ops: []api.Op{{Kind: api.OpDelete, Path: "docs/deep", Base: r.seq()}}}); err != nil {
		t.Fatal(err)
	}
	status, s = export(out)
	if status != ExitFailed || s.Removed != 1 || s.Written != 1 || len(s.Kept) != 1 || read("top") != "mine" || read("docs/a.txt") != "two" {
		t.Fatalf("update: %d %+v", status, s)
	}
	if s.Files != 1 || s.Bytes != 3 {
		t.Errorf("a file that was kept counts as exported: %+v", s)
	}
	if _, err := os.Stat(filepath.Join(out, "docs/deep")); !os.IsNotExist(err) {
		t.Errorf("a folder that is gone stayed: %v", err)
	}

	past := filepath.Join(t.TempDir(), "past")
	if status, s = export("--at", fmt.Sprint(first), past, "x/docs"); status != 0 || s.Files != 2 {
		t.Fatalf("past: %d %+v", status, s)
	}
	if data, _ := os.ReadFile(filepath.Join(past, "a.txt")); string(data) != "one" {
		t.Errorf("past has %q", data)
	}
	// What could not be written does not count either.
	if err := os.Remove(filepath.Join(past, "a.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(past, "a.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if status, s = export("--at", fmt.Sprint(first), past, "x/docs"); status != ExitFailed || len(s.Failed) != 1 || s.Files != 1 || s.Bytes != int64(len(big)) {
		t.Errorf("one could not be written: %d %+v", status, s)
	}
	used := folder(t, map[string]string{"precious": "p"})
	if status, _, errOut := r.cli("", "export", used); status == 0 || !strings.Contains(errOut, "other files") {
		t.Errorf("a folder in use: %d %q", status, errOut)
	}

	// A link put where a folder goes is not followed.
	outside := t.TempDir()
	linked := filepath.Join(t.TempDir(), "linked")
	export(linked, "x/docs")
	r.write("docs/new/file", "n")
	if err := os.Symlink(outside, filepath.Join(linked, "new")); err != nil {
		t.Skip(err)
	}
	status, s = export(linked, "x/docs")
	if entries, _ := os.ReadDir(outside); len(entries) != 0 || status != ExitFailed || len(s.Failed) == 0 {
		t.Errorf("through a link: %d %+v %v", status, s, entries)
	}
}

func TestExportNames(t *testing.T) {
	file := func(p string) api.Entry { return api.Entry{Path: p, Kind: api.File} }
	entries := []api.Entry{file(".bonito-export"), {Path: ".git", Kind: api.Folder}, file(".git/config"), file("A.txt"),
		file("CON.txt"), file("_.git"), file("a.txt"), file("dots."), file(".."), file("é"), file("é"), file("w:x")}
	for goos, want := range map[string][]string{
		"linux":   {".bonito-export (2)", "_.git", "_.git/config", "A.txt", "CON.txt", "_ (2).git", "a (2).txt", "dots.", "_", "é", "é (2)", "w:x"},
		"windows": {".bonito-export (2)", "_.git", "_.git/config", "A.txt", "_CON.txt", "_ (2).git", "a (2).txt", "dots_", "_", "é", "é (2)", "w_x"},
	} {
		items, renamed := localPlan(entries, "", goos)
		var got []string
		for _, it := range items {
			got = append(got, it.local)
		}
		if !slices.Equal(got, want) || len(renamed) < 6 {
			t.Errorf("%s: %q, %q", goos, got, renamed)
		}
	}
}

func TestImportGit(t *testing.T) {
	needGit(t)
	src := t.TempDir()
	gitRun(t, src, "init", "-q", "-b", "main")
	write := func(p, text string) {
		t.Helper()
		full := filepath.Join(src, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mv := func(from, to string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(src, to)), 0o755); err != nil {
			t.Fatal(err)
		}
		gitRun(t, src, "mv", "-f", from, to)
	}
	n := 0
	commit := func(message string) {
		t.Helper()
		n++
		gitRun(t, src, "add", "-A")
		gitRun(t, src, "commit", "-q", "--allow-empty", "--allow-empty-message", "--cleanup=verbatim",
			"--date=@"+strconv.Itoa(1600000000+n*3600)+" +0530", "--author=Zoë Q <z@example.org>", "-m", message)
	}
	long := func(s string) string { return strings.Repeat(s+" line of some length\n", 20) }
	write("dir/a", long("a"))
	write("dir/b", long("b"))
	write("dir/sub/c", long("c"))
	write("x", long("x"))
	write("y", long("y"))
	write("Case/one", long("1"))
	write("Case/two", long("2"))
	write("run.sh", "#!/bin/sh\n")
	write("big", strings.Repeat("big", 100000))
	commit("first\n\nwith a body\n\nSigned-off-by: Z")
	mv("dir", "moved/dir") // a folder
	commit(`a "quoted" message`)
	mv("x", "tmp")
	mv("y", "x")
	mv("tmp", "y")
	commit("swap\n\nBonito-Commit: 7") // Part of the message, not an export trailer.
	mv("y", "y2")
	write("y/inside", long("in"))
	commit("a file becomes a folder")
	gitRun(t, src, "rm", "-q", "-r", "y")
	mv("y2", "y")
	commit("and back")
	mv("Case", "tmpcase")
	mv("tmpcase", "case")
	commit("case only")
	if err := os.Chmod(filepath.Join(src, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	write("moved/dir/a", long("a")+"more\n")
	mv("moved/dir/b", "other/b")
	commit("")
	gitRun(t, src, "rm", "-q", "-r", "moved", "case/one")
	commit("delete")
	commit("nothing")
	gitRun(t, src, "checkout", "-q", "-b", "side", "HEAD~1")
	write("from-side", long("s"))
	commit("on the side")
	gitRun(t, src, "checkout", "-q", "main")
	gitRun(t, src, "merge", "-q", "--no-ff", "-m", "merge side", "side")

	r := newRig(t)
	status, out, errOut := r.cli("", "import", "--git", src, "--dry-run")
	if status != 0 || !strings.Contains(out, "Would import 10 commits") || r.seq() != 0 {
		t.Fatalf("dry run: %d %q %q", status, out, errOut)
	}
	// Stop part way, by a commit that the server cannot take, then go on.
	stop := &stopsAfter{Drive: r.drive, left: 4}
	r.drive = stop
	status, out, errOut = r.cli("", "import", "--git", src, "in")
	if status == 0 || !strings.Contains(errOut, "Run the same command again") || r.seq() != 4 {
		t.Fatalf("stopped: %d %q %q, seq %d", status, out, errOut, r.seq())
	}
	r.drive = stop.Drive
	past := stop.past
	if past == nil {
		t.Log("the server does not keep Past yet: resuming is not checked")
		r = newRig(t)
	}
	status, out, errOut = r.cli("", "import", "--git", src, "in")
	if status != 0 || !strings.Contains(out, "With nothing a drive keeps: 1 commit") || !strings.Contains(out, "Merges: 1.") {
		t.Fatalf("import: %d %q %q", status, out, errOut)
	}
	// The files at every step are the files of the commit it came from.
	ids := strings.Fields(gitRun(t, src, "rev-list", "--first-parent", "--reverse", "HEAD"))
	var want []string
	for _, id := range ids {
		if tree := strings.TrimSpace(gitRun(t, src, "rev-parse", id+"^{tree}")); len(want) == 0 || want[len(want)-1] != tree {
			want = append(want, tree)
		}
	}
	dst := filepath.Join(t.TempDir(), "back")
	if status, out, errOut = r.cli("", "export", "--git", dst, "in"); status != 0 {
		t.Fatalf("export: %d %q %q", status, out, errOut)
	}
	if got := strings.Fields(gitRun(t, dst, "log", "--reverse", "--format=%T", "main")); !slices.Equal(got, want) {
		t.Fatalf("trees\n%q\nwant\n%q\n%s", got, want, gitRun(t, dst, "log", "--reverse", "--stat", "--format=%s %T"))
	}
	// The folder move and the case change each stayed one move.
	moves := map[int64]int{}
	for after := int64(0); ; {
		page, err := r.seed.Changes(t.Context(), after, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range page.Changes {
			if c.Kind == api.OpMove {
				moves[c.Seq]++
			}
		}
		if after = page.Next; !page.More {
			break
		}
	}
	if moves[2] != 1 || moves[6] != 1 {
		t.Errorf("moves in each commit: %v", moves)
	}
	if past != nil {
		written := func(repo string) (all []string) {
			out := gitRun(t, repo, "log", "--first-parent", "-z", "--date=raw", "--format=%an <%ae> %ad|%B", "HEAD")
			for _, commit := range strings.Split(strings.Trim(out, "\x00"), "\x00") {
				who, message, _ := strings.Cut(commit, "|")
				if repo == dst {
					message, _ = gitio.Strip(message)
				}
				if message = strings.TrimRight(message, "\n"); message != "nothing" {
					all = append(all, who+"|"+message)
				}
			}
			return all
		}
		if a, b := written(src), written(dst); !slices.Equal(a, b) {
			t.Errorf("authors and messages\n%q\n%q", a, b)
		}
	}
	// What is new is added.
	write("later", "l")
	commit("later")
	if status, out, errOut = r.cli("", "import", "--git", src, "in"); past != nil && (status != 0 || !strings.Contains(out, "Imported 1 commit ")) {
		t.Fatalf("later: %d %q %q", status, out, errOut)
	}
}

func TestImportGitAgainKeepsChangesOnTheDrive(t *testing.T) {
	needGit(t)
	writeFiles := func(t *testing.T, dir string, files map[string]string) {
		t.Helper()
		for p, text := range files {
			if err := os.WriteFile(filepath.Join(dir, p), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tt := range []struct {
		name   string
		change func(r *rig, src string)
		file   string // that the second commit changes too, or empty
	}{
		{"edited in both", func(r *rig, src string) {
			r.write("a.md", "theirs")
			writeFiles(t, src, map[string]string{"a.md": "two"})
		}, "a.md"},
		{"deleted in git", func(r *rig, src string) {
			r.write("a.md", "theirs")
			gitRun(t, src, "rm", "-q", "a.md")
		}, "a.md"},
		{"renamed in git", func(r *rig, src string) {
			r.write("a.md", "theirs")
			gitRun(t, src, "mv", "a.md", "b.md")
		}, "a.md"},
		{"new in both", func(r *rig, src string) {
			r.write("new.md", "theirs")
			writeFiles(t, src, map[string]string{"new.md": "two"})
		}, "new.md"},
		{"the same change in both", func(r *rig, src string) {
			r.write("a.md", "two")
			r.write("other.md", "theirs")
			writeFiles(t, src, map[string]string{"a.md": "two"})
		}, ""},
		{"another file", func(r *rig, src string) {
			r.write("other.md", "theirs")
			writeFiles(t, src, map[string]string{"a.md": "two", "empty": "", "new.md": "new"})
			gitRun(t, src, "rm", "-q", "was-empty")
		}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src := t.TempDir()
			gitRun(t, src, "init", "-q", "-b", "main")
			commit := func(message string) {
				t.Helper()
				gitRun(t, src, "add", "-A")
				gitRun(t, src, "commit", "-q", "-m", message)
			}
			writeFiles(t, src, map[string]string{"a.md": "one", "other.md": "one", "empty": "x", "was-empty": ""})
			commit("one")
			r := newRig(t)
			if status, out, errOut := r.cli("", "import", "--git", src); status != 0 {
				t.Fatalf("first: %d %q %q", status, out, errOut)
			}
			tt.change(r, src)
			commit("two")
			if tt.file == "" {
				if status, out, errOut := r.cli("", "import", "--git", src); status != 0 || r.read("a.md") != "two" || r.read("other.md") != "theirs" {
					t.Fatalf("again: %d %q %q", status, out, errOut)
				}
				return
			}
			before := r.seq()
			for _, args := range [][]string{{"import", "--git", src, "--dry-run"}, {"import", "--git", src}} {
				status, out, errOut := r.cli("", args...)
				if status != ExitConflict || out != "" || !strings.Contains(errOut, tt.file+" has changes on the drive") || !strings.Contains(errOut, "1 of 2 commits were imported") {
					t.Errorf("%q: %d %q %q", args, status, out, errOut)
				}
				if got := r.read(tt.file); got != "theirs" || r.seq() != before {
					t.Fatalf("%q left %q, seq %d after %d", args, got, r.seq(), before)
				}
			}
			// What the message says to do works.
			if status, _, errOut := r.cli("", "mv", tt.file, "mine.md"); status != 0 {
				t.Fatal(errOut)
			}
			if status, out, errOut := r.cli("", "import", "--git", src); status != 0 || r.read("mine.md") != "theirs" {
				t.Errorf("after the rename: %d %q %q", status, out, errOut)
			}
		})
	}
}

type stopsAfter struct {
	api.Drive
	left int
	past *api.Past
}

func (s *stopsAfter) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if s.left == 0 {
		return api.CommitResult{}, api.Errorf(api.CodeForbidden, "No more.")
	}
	s.left--
	result, err := s.Drive.Commit(ctx, req)
	if page, herr := s.Drive.History(ctx, api.HistoryOptions{Limit: 1}); herr == nil && len(page.Changes) > 0 {
		if p := page.Changes[0].Past; p != nil {
			s.past = p
		}
	}
	return result, err
}

func TestImportGitLeavesOut(t *testing.T) {
	needGit(t)
	src := t.TempDir()
	gitRun(t, src, "init", "-q", "-b", "main")
	bad := "bad\x01name"
	if runtime.GOOS == "windows" {
		bad = "bad\x7fname" // Windows allows DEL in a file name.
	}
	for p, text := range map[string]string{"ok": "ok", ".env": "secret", "node_modules/x": "x", bad: "b"} {
		full := filepath.Join(src, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(t, src, "add", "-A", "-f")
	if runtime.GOOS == "windows" {
		// A Git symlink is a mode 120000 blob containing its target, here "ok".
		blob := strings.TrimSpace(gitRun(t, src, "rev-parse", ":ok"))
		gitRun(t, src, "update-index", "--add", "--cacheinfo", "120000", blob, "link")
	} else {
		if err := os.Symlink("ok", filepath.Join(src, "link")); err != nil {
			t.Skip(err)
		}
		gitRun(t, src, "add", "-f", "link")
	}
	gitRun(t, src, "commit", "-q", "-m", strings.Repeat("é", 6000))
	// The repository names programs to run; none of them may.
	ran := filepath.ToSlash(filepath.Join(t.TempDir(), "ran"))
	gitRun(t, src, "config", "log.showSignature", "true")
	gitRun(t, src, "config", "gpg.program", "touch "+ran)
	gitRun(t, src, "config", "core.fsmonitor", "touch "+ran)
	gitRun(t, src, "config", "diff.external", "touch "+ran)

	r := newRig(t)
	status, out, errOut := r.cli("", "import", "--git", src, "--json")
	var s gitImportSummary
	if err := json.Unmarshal([]byte(out), &s); err != nil || status != 0 {
		t.Fatalf("%d %q %q", status, out, errOut)
	}
	if s.Commits != 1 || s.Shortened != 1 || s.LeftOut["links"] != 1 || s.LeftOut["files that stay on a computer"] != 2 || s.LeftOut["names a drive cannot hold"] != 1 || r.read("ok") != "ok" {
		t.Errorf("%+v", s)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the repository ran a program")
	}
	r.write("mine", "m")
	full := newRig(t)
	full.write("mine", "m")
	if status, _, errOut := full.cli("", "import", "--git", src); status != ExitConflict || !strings.Contains(errOut, "empty folder") {
		t.Errorf("into a folder in use: %d %q", status, errOut)
	}
}
