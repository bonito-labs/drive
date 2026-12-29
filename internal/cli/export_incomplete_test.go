package cli

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestExportGitIncompleteSnapshot(t *testing.T) {
	needGit(t)
	d := newDesk(t)
	d.at("team", "docs/keep.txt", "kept\n")
	d.at("team", "docs/x.txt", "there\n")
	d.ok("mv", "--drive", "team", "docs/x.txt", "outside/x.txt")
	page, err := d.drive.History(t.Context(), api.HistoryOptions{})
	if err != nil || page.More {
		t.Fatal("cannot read reference history")
	}
	moments := map[int64]time.Time{}
	for _, change := range page.Changes {
		moments[change.Seq] = change.Time
	}
	start, end := moments[2], moments[3]
	if start.IsZero() || !start.Before(end) {
		t.Fatal("missing reference times")
	}
	when := start.Add(end.Sub(start) / 2).Format(time.RFC3339Nano)
	d.ok("draft", "new", "work", "docs")
	draft := draftShown(t, d, "team/work")
	token, err := d.owner.CreateToken(t.Context(), api.TokenRequest{
		Label: "writer", Kind: api.AgentToken, Grants: []api.Grant{{Drive: draft.ID, Write: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	agent := &desk{t: t, vars: map[string]string{
		"HOME": home, "USERPROFILE": home, "BONITO_HOME": home, "BONITO_URL": d.url, "BONITO_TOKEN": token.Secret,
	}}
	check := func(t *testing.T, dir string) {
		t.Helper()
		if got := gitRun(t, dir, "ls-tree", "-r", "--name-only", "main"); got != "docs/keep.txt\n" {
			t.Errorf("partial tree: %q", got)
		}
		if got := gitRun(t, dir, "show", "main:docs/keep.txt"); got != "kept\n" {
			t.Errorf("wrong bytes at tip")
		}
	}
	for name, at := range map[string]string{"numeric": "2", "date": when} {
		for _, stream := range []bool{false, true} {
			kind := "directory"
			if stream {
				kind = "stream"
			}
			t.Run(name+"/"+kind, func(t *testing.T) {
				dir := filepath.Join(t.TempDir(), "out")
				dest := dir
				if stream {
					dest = "-"
				}
				r := agent.run("export", "--git", dest, "--at", at)
				text := r.out
				if stream {
					text = r.errOut
				}
				if r.status != ExitFailed || !strings.Contains(text, "docs/x.txt at commit 2") || !strings.Contains(text, "Missing from the last commit") {
					t.Errorf("incomplete export: status %d, warning %t, missing list %t", r.status, strings.Contains(text, "docs/x.txt at commit 2"), strings.Contains(text, "Missing from the last commit"))
				}
				if stream {
					if !strings.HasPrefix(r.out, "feature done\n") || !strings.HasSuffix(r.out, "done\n") {
						t.Fatal("stream is unfinished")
					}
					if err := os.Mkdir(dir, 0700); err != nil {
						t.Fatal(err)
					}
					gitRun(t, dir, "init", "-q", "--template=", "-b", "main")
					cmd := gitCommand(t.Context(), dir, "fast-import", "--quiet")
					cmd.Stdin = strings.NewReader(r.out)
					if err := cmd.Run(); err != nil {
						t.Fatal(err)
					}
					check(t, dir)
					return
				}
				check(t, dir)
				if data, err := os.ReadFile(filepath.Join(dir, "docs", "keep.txt")); err != nil || string(data) != "kept\n" {
					t.Fatal("wrong checked-out bytes")
				}
				before := gitRun(t, dir, "rev-parse", "main")
				again := agent.run("export", "--git", dir, "--at", at, "--json")
				var summary struct {
					Commits int      `json:"commits"`
					Missing []string `json:"missing_from_last_commit"`
				}
				if again.status != ExitFailed || json.Unmarshal([]byte(again.out), &summary) != nil || summary.Commits != 0 || !slices.Equal(summary.Missing, []string{"docs/x.txt"}) || gitRun(t, dir, "rev-parse", "main") != before {
					t.Errorf("repeating the export lost the missing-file report or changed main, status %d", again.status)
				}
				if now := agent.run("export", "--git", dir); now.status != 0 || strings.Contains(now.out, "Missing from the last commit") {
					t.Errorf("continuing past the move: status %d", now.status)
				}
				check(t, dir)
			})
		}
	}
	t.Run("current", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "out")
		r := agent.run("export", "--git", dir)
		if r.status != 0 || !strings.Contains(r.out, "docs/x.txt at commit 2") || strings.Contains(r.out, "Missing from the last commit") {
			t.Fatalf("only a historical version is unreadable, status %d", r.status)
		}
		check(t, dir)
	})
	t.Run("owner", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "out")
		d.ok("export", "--git", dir, "--at", when, "team")
		if got := gitRun(t, dir, "show", "main:docs/x.txt"); got != "there\n" {
			t.Fatal("owner snapshot lacks moved bytes")
		}
	})
}

type exportListing struct {
	api.Drive
	list    func(api.ListOptions, *api.EntryPage) error
	changes func(*api.ChangePage)
}

func (d exportListing) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	p, err := d.Drive.List(ctx, opt)
	if err == nil && d.list != nil {
		err = d.list(opt, &p)
	}
	return p, err
}

func (d exportListing) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	p, err := d.Drive.Changes(ctx, after, limit)
	if err == nil && d.changes != nil {
		d.changes(&p)
	}
	return p, err
}

func TestExportGitDisagreement(t *testing.T) {
	needGit(t)
	for _, name := range []string{"fresh", "incremental", "stream"} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.write("one", "first")
			dir := filepath.Join(t.TempDir(), "repo")
			var tip string
			if name == "incremental" {
				if n, _, err := r.cli("", "export", "--git", dir); n != 0 {
					t.Fatal(err)
				}
				tip = gitRun(t, dir, "rev-parse", "main")
				if err := os.WriteFile(filepath.Join(dir, "one"), []byte("local edit"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if name == "stream" {
				dir = "-"
			}
			r.write("two", "second")
			r.write("three", strings.Repeat("z", 100000))
			r.drive = exportListing{Drive: r.drive, changes: func(page *api.ChangePage) {
				page.Changes = slices.DeleteFunc(page.Changes, func(c api.Change) bool { return c.Seq == 2 })
			}}
			n, out, err := r.cli("", "export", "--git", dir)
			if n != ExitFailed || !strings.Contains(err, "do not match") && !strings.Contains(err, "does not match") {
				t.Errorf("disagreement: %d %q", n, err)
			}
			switch name {
			case "incremental":
				if gitRun(t, dir, "rev-parse", "main") != tip {
					t.Error("moved main")
				}
				if b, e := os.ReadFile(filepath.Join(dir, "one")); e != nil || string(b) != "local edit" {
					t.Error("lost local edit")
				}
			case "fresh":
				if gitCommand(t.Context(), dir, "rev-parse", "--verify", "--quiet", gitRef).Run() == nil {
					t.Error("published a mismatched tree")
				}
			case "stream":
				if !strings.HasPrefix(out, "feature done\n") || strings.HasSuffix(out, "done\n") {
					t.Error("missing required abort of partial stream")
				}
			}
		})
	}
}

type missingExportBlock struct{ api.Drive }

func (d missingExportBlock) ReadBlock(context.Context, string, int64, int64) (io.ReadCloser, error) {
	return nil, api.Errorf(api.CodeForbidden, "not readable")
}

func TestExportGitBlockUnavailable(t *testing.T) {
	needGit(t)
	r := newRig(t)
	r.write("note", "one")
	r.drive = missingExportBlock{r.drive}
	n, out, _ := r.cli("", "export", "--git", "-")
	if n != ExitFailed || !strings.HasSuffix(out, "done\n") {
		t.Fatalf("missing first block, status %d", n)
	}
}

func TestExportGitChecksPriorView(t *testing.T) {
	needGit(t)
	for _, direction := range []string{"wider", "narrower", "new file after last commit"} {
		t.Run(direction, func(t *testing.T) {
			r := newRig(t)
			if direction == "new file after last commit" {
				r.write("docs/inside", "mine")
				r.write("another", "other")
			} else {
				r.write("another", "other")
				r.write("docs/inside", "mine")
			}
			owner := r.drive
			limited := r.mem.Open(apitest.Grant{Actor: api.Actor{User: "u9", Name: "Sam"}, Prefix: "docs"})
			first, second := limited, owner
			if direction == "narrower" {
				first, second = second, first
			}
			dir := filepath.Join(t.TempDir(), "copy")
			r.drive = first
			if n, _, err := r.cli("", "export", "--git", dir); n != 0 {
				t.Fatalf("initial: %d %q", n, err)
			}
			tip := gitRun(t, dir, "rev-parse", "main")
			r.drive = second
			n, _, err := r.cli("", "export", "--git", dir)
			if direction == "new file after last commit" {
				// The file was created after the last commit actually in the repository,
				// so the next export can add it normally.
				if n != 0 || gitRun(t, dir, "show", "main:another") != "other" || gitRun(t, dir, "show", "main:docs/inside") != "mine" {
					t.Fatalf("new file: %d %q", n, err)
				}
				return
			}
			if n != ExitFailed || !strings.Contains(err, "new folder") || strings.Contains(err, "another") {
				t.Errorf("changed view: %d %q", n, err)
			}
			if got := gitRun(t, dir, "rev-parse", "main"); got != tip {
				t.Error("main changed")
			}
		})
	}
}

func TestExportGitChecksListing(t *testing.T) {
	needGit(t)
	for _, kind := range []string{"path", "content", "mode", "extra", "error", "new epoch", "not found"} {
		t.Run(kind, func(t *testing.T) {
			r := newRig(t)
			r.write("one", "first")
			drive := exportListing{Drive: r.drive, list: func(opt api.ListOptions, p *api.EntryPage) error {
				if !opt.Recursive || opt.AsOf != 1 {
					t.Fatal("wrong listing")
				}
				switch kind {
				case "path":
					p.Entries[0].Path = "moved"
				case "content":
					p.Entries[0].CID = "different"
				case "mode":
					p.Entries[0].Exec = true
				case "extra":
					p.Entries = nil
				case "error":
					return api.Errorf(api.CodeUnavailable, "temporarily unavailable")
				case "new epoch":
					p.Snapshot.Epoch = "restored"
				case "not found":
					return api.Errorf(api.CodeNotFound, "no such snapshot")
				}
				return nil
			}}
			want := ExitFailed
			switch kind {
			case "new epoch":
				want = ExitConflict
			case "not found":
				drive.changes = func(p *api.ChangePage) { p.Changes = nil }
				want = ExitNotFound
			}
			r.drive = drive
			n, out, err := r.cli("", "export", "--git", "-")
			if n != want || strings.HasSuffix(out, "done\n") || err == "" {
				t.Errorf("listing mismatch: %d %q", n, err)
			}
		})
	}
}

func TestExportGitConcurrentListing(t *testing.T) {
	needGit(t)
	r := newRig(t)
	r.write("a", "one")
	r.write("b", "two")
	var pages []int64
	r.drive = exportListing{Drive: r.drive, list: func(opt api.ListOptions, p *api.EntryPage) error {
		pages = append(pages, opt.AsOf)
		if len(pages) == 1 {
			// Make the first page end after a, then change b before it is listed.
			if len(p.Entries) != 2 {
				t.Fatal("wrong initial listing")
			}
			opt.Limit = 1
			first, err := r.seed.List(t.Context(), opt)
			if err != nil || first.Cursor == "" {
				t.Fatal("missing page continuation")
			}
			*p = first
			r.write("b", "three")
		}
		return nil
	}}
	dir := filepath.Join(t.TempDir(), "repo")
	if n, _, err := r.cli("", "export", "--git", dir); n != 0 {
		t.Fatalf("export: %d %q", n, err)
	}
	if !slices.Equal(pages, []int64{2, 2}) || gitRun(t, dir, "show", "main:b") != "two" {
		t.Errorf("mixed snapshots, pages %v", pages)
	}
	pages = nil
	r.drive = exportListing{Drive: r.seed, list: func(opt api.ListOptions, p *api.EntryPage) error {
		pages = append(pages, opt.AsOf)
		return nil
	}}
	if n, _, err := r.cli("", "export", "--git", dir); n != 0 {
		t.Fatalf("continue: %d %q", n, err)
	}
	if !slices.Equal(pages, []int64{2}) || gitRun(t, dir, "show", "main:b") != "three" {
		t.Errorf("continuation: %v", pages)
	}
	pages = nil
	if n, _, err := r.cli("", "export", "--git", dir); n != 0 || len(pages) != 0 {
		t.Errorf("unchanged tip: %d %q %v", n, err, pages)
	}
	gitRun(t, dir, "config", "--local", "bonito.checked", "older")
	if n, _, err := r.cli("", "export", "--git", dir); n != 0 || !slices.Equal(pages, []int64{3}) {
		t.Errorf("unknown tip: %d %q %v", n, err, pages)
	}
}

// Selecting a part with unrestricted access does not filter the drive log.
// A folder grant does, even for a repository of that same part.
func TestExportGitOwnerPart(t *testing.T) {
	needGit(t)
	r := newRig(t)
	r.write("docs/note", "one")
	owner := r.drive
	scoped := r.mem.Open(apitest.Grant{Actor: api.Actor{User: "u9", Name: "Sam"}, Prefix: "docs"})
	dir := filepath.Join(t.TempDir(), "export")
	check := func(d api.Drive, body string, want ...int64) {
		t.Helper()
		var pages []int64
		r.drive = exportListing{Drive: d, list: func(o api.ListOptions, _ *api.EntryPage) error {
			pages = append(pages, o.AsOf)
			return nil
		}}
		n, _, err := r.cli("", "export", "--git", dir, "x/docs")
		if n != 0 || !slices.Equal(pages, want) || gitRun(t, dir, "show", "main:note") != body {
			t.Errorf("export status %d, listing %v, want %v: %s", n, pages, want, err)
		}
	}
	check(owner, "one", 1)
	check(owner, "one")
	check(scoped, "one", 1)
	r.write("outside", "two")
	check(owner, "one", 1)
	check(owner, "one", 1)
	r.write("docs/note", "three")
	check(owner, "three", 1)
	check(owner, "three")
	r.write("outside", "four")
	r.write("docs/note", "five")
	check(scoped, "five", 3, 5)
	check(scoped, "five", 5)
	check(owner, "five", 5)
	check(owner, "five")

	// A gap in the owner log must still force a check.
	r.write("docs/new", "six")
	r.write("docs/note", "seven")
	r.drive = exportListing{Drive: owner, changes: func(p *api.ChangePage) {
		p.Changes = slices.DeleteFunc(p.Changes, func(c api.Change) bool { return c.Seq == 6 })
	}}
	n, _, err := r.cli("", "export", "--git", dir, "x/docs")
	if n != ExitFailed || !strings.Contains(err, "bonito export --at 7") || gitRun(t, dir, "show", "main:note") != "five" {
		t.Fatalf("gap: %d %q", n, err)
	}
}

func TestExportGitStaleContents(t *testing.T) {
	needGit(t)
	r := newRig(t)
	r.write("note", "old")
	dir := filepath.Join(t.TempDir(), "export")
	if n, _, err := r.cli("", "export", "--git", dir); n != 0 {
		t.Fatal(err)
	}
	// A previous client could leave old bytes at the same path and mode.
	gitRun(t, dir, "config", "--unset", "bonito.checked")
	r.drive = exportListing{Drive: r.drive, list: func(o api.ListOptions, p *api.EntryPage) error {
		if o.AsOf == 1 {
			p.Entries[0].CID = api.HashBlock([]byte("new"))
		}
		return nil
	}}
	before := exportedFiles(t, dir)
	for _, advance := range []bool{false, true} {
		if advance {
			r.write("copy", "new")
		}
		n, _, err := r.cli("", "export", "--git", dir)
		if n != ExitFailed || !strings.Contains(err, "commit 1.") || !strings.Contains(err, "new folder") || !maps.Equal(before, exportedFiles(t, dir)) {
			t.Errorf("accepted or changed a stale export: %d %q", n, err)
		}
	}
}
