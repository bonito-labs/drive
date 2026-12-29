package security

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/config"
)

// signedIn is a throwaway home whose bonito is signed in at url.
func (r *rig) signedIn(url, token string) string {
	home := r.t.TempDir()
	env := func(key string) string {
		if key == "BONITO_HOME" {
			return filepath.Join(home, "bonito")
		}
		return ""
	}
	r.must(config.Update(env, func(c *config.Config) error {
		c.Set(config.Server{Name: "s", URL: url, Token: token, Drive: "team"})
		c.Default = "s/team"
		return nil
	}))
	return home
}

// bonito runs a command and returns what it printed, stopped after half a minute.
func (r *rig) bonito(home string, args ...string) (string, error) {
	cmd := command(home, args...)
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1")
	var out logText
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = time.Second
	r.must(cmd.Start())
	stop := time.AfterFunc(30*time.Second, func() { cmd.Process.Kill() })
	err := cmd.Wait()
	if !stop.Stop() {
		r.failf("bonito %s did not end", strings.Join(args, " "))
	}
	return out.String(), err
}

type logText struct{ strings.Builder }

func needGit() {
	if _, err := exec.LookPath("git"); err != nil {
		panic(skipCheck{"git is not installed"})
	}
}

// git runs git as a person with an empty home would.
func (r *rig) git(home, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(r.ctx, "git", append([]string{"-C", dir, "-c", "user.name=Ann", "-c", "user.email=ann@example.com"}, args...)...)
	cmd.Env = []string{"HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.TempDir()}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (r *rig) mustGit(home, dir string, args ...string) string {
	out, err := r.git(home, dir, args...)
	if err != nil {
		r.must(fmt.Errorf("git %q: %v: %s", args, err, out))
	}
	return out
}

func (r *rig) disk(file, content string) {
	r.must(os.MkdirAll(filepath.Dir(file), 0o755))
	r.must(os.WriteFile(file, []byte(content), 0o644))
}

func (r *rig) userOf(secret string) string {
	me, err := r.account(secret).Me(r.ctx)
	r.must(err)
	return me.User.ID
}

// onDisk lists everything below dir, with the content of the plain files.
func (r *rig) onDisk(dir string) map[string]string {
	found := map[string]string{}
	r.must(filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		found[filepath.ToSlash(rel)] = ""
		if e.Type().IsRegular() {
			data, err := os.ReadFile(p)
			found[filepath.ToSlash(rel)] = string(data)
			return err
		}
		return nil
	}))
	return found
}

func exists(file string) bool {
	_, err := os.Lstat(file)
	return err == nil
}

func mkdir(p string) api.Op { return api.Op{Kind: api.OpMkdir, Path: p} }

var transferChecks = []serverCheck{
	{"ExportDoesNotFollowPlantedLinks", func(r *rig) {
		unixOnly()
		owner := r.open(r.owner.Secret)
		for _, p := range []string{"docs/a.txt", "docs/gone.txt", "b.txt"} {
			r.write(owner, p, "one")
		}
		home, out, outside := r.signedIn(r.web.URL, r.owner.Secret), filepath.Join(r.t.TempDir(), "out"), r.t.TempDir()
		if said, err := r.bonito(home, "export", out); err != nil {
			r.must(fmt.Errorf("export: %v: %s", err, said))
		}
		for _, name := range []string{"a.txt", "gone.txt", "victim"} {
			r.disk(filepath.Join(outside, name), "one")
		}
		r.must(os.RemoveAll(filepath.Join(out, "docs")))
		r.must(os.Symlink(outside, filepath.Join(out, "docs")))
		r.must(os.Remove(filepath.Join(out, "b.txt")))
		r.must(os.Symlink(filepath.Join(outside, "victim"), filepath.Join(out, "b.txt")))
		r.write(owner, "docs/a.txt", "two")
		r.write(owner, "b.txt", "two")
		r.write(owner, "docs/new.txt", "two")
		gone := r.entry(owner, "docs/gone.txt")
		_, err := r.commit(owner, api.Op{Kind: api.OpDelete, Path: "docs/gone.txt", Base: gone.Rev})
		r.must(err)
		said, err := r.bonito(home, "export", out)
		if err == nil {
			r.failf("an export over planted links says nothing is wrong: %s", said)
		}
		want := map[string]string{"a.txt": "one", "gone.txt": "one", "victim": "one"}
		if now := r.onDisk(outside); fmt.Sprint(now) != fmt.Sprint(want) {
			r.failf("an export changed files outside its folder through a link: %v", now)
		}
		// The mark itself turned into a link must not be read or written through.
		r.disk(filepath.Join(outside, "mark"), "{}")
		r.must(os.Remove(filepath.Join(out, ".bonito-export")))
		r.must(os.Symlink(filepath.Join(outside, "mark"), filepath.Join(out, ".bonito-export")))
		if _, err := r.bonito(home, "export", out); err == nil || r.onDisk(outside)["mark"] != "{}" {
			r.failf("an export goes on with a link for its mark")
		}
	}},
	{"ExportGivesNoBareRepository", func(r *rig) {
		needGit()
		unixOnly()
		owner := r.open(r.owner.Secret)
		r.write(owner, "shared/a.txt", "a")
		writer := r.open(r.token(r.owner.Secret, api.SandboxToken, api.Grant{Drive: r.drive, Folder: "shared", Write: true}).Secret)
		marker := filepath.Join(r.t.TempDir(), "run-by-git")
		// The layout of a repository without the name .git, which git takes for one all the same.
		_, err := r.commit(writer,
			put("shared/HEAD", "ref: refs/heads/main\n", 0),
			put("shared/config", "[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tworktree = work\n\tfsmonitor = \"echo ran > '"+marker+"'; false\"\n", 0),
			put("shared/work/a.txt", "a", 0), mkdir("shared/objects"), mkdir("shared/refs"))
		if err != nil {
			return
		}
		home, out := r.signedIn(r.web.URL, r.owner.Secret), filepath.Join(r.t.TempDir(), "out")
		if said, err := r.bonito(home, "export", out); err != nil {
			r.must(fmt.Errorf("export: %v: %s", err, said))
		}
		said, _ := r.git(home, filepath.Join(out, "shared"), "status")
		if exists(marker) {
			r.failf("a token for one folder wrote a bare repository; git status in the exported folder ran its program: %.200s", said)
		}
	}},
	{"ExportSaysWhatItWroteThatRuns", func(r *rig) {
		unixOnly()
		owner := r.open(r.owner.Secret)
		names := []string{".envrc", ".claude/settings.json", ".vscode/tasks.json", "open-me.command"}
		var ops []api.Op
		for _, name := range names {
			op := put(name, "harmless", 0)
			op.Exec = name == "open-me.command"
			ops = append(ops, op)
		}
		_, err := r.commit(owner, ops...)
		r.must(err)
		home, out := r.signedIn(r.web.URL, r.owner.Secret), filepath.Join(r.t.TempDir(), "out")
		said, err := r.bonito(home, "export", out)
		r.must(err)
		var silent []string
		for _, name := range names {
			if exists(filepath.Join(out, name)) && !strings.Contains(said, name) {
				silent = append(silent, name)
			}
		}
		if len(silent) > 0 {
			r.failf("export wrote files that tools on this computer run, one of them executable, and named none: %v", silent)
		}
	}},
	{"GitExportTakesAnyDate", func(r *rig) {
		needGit()
		editor, _ := r.person("Eve", api.Editor)
		home := r.signedIn(r.web.URL, r.owner.Secret)
		for i, year := range []int{1, 1960, 9998} {
			info, err := r.account(r.owner.Secret).CreateDrive(r.ctx, fmt.Sprintf("y%d", i))
			r.must(err)
			r.must(r.account(r.owner.Secret).SetMember(r.ctx, info.ID, r.userOf(editor.Secret), api.Editor))
			_, err = r.openIn(editor.Secret, info.ID).Commit(r.ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put("old.txt", "a", 0)},
				Past: &api.Past{Author: "Old Hand", Email: "old@example.com", Time: time.Date(year, 6, 1, 0, 0, 0, 0, time.UTC)}})
			r.must(err)
			repo := filepath.Join(r.t.TempDir(), "repo")
			if said, err := r.bonito(home, "export", "--drive", info.Name, "--git", repo); err != nil {
				r.failf("one commit dated in the year %d stops the git export of its drive: %s", year, strings.TrimSpace(said))
			} else if said, err := r.git(home, repo, "fsck", "--strict"); err != nil {
				r.failf("one commit dated in the year %d makes a repository that git calls damaged: %s", year, strings.TrimSpace(said))
			}
		}
	}},
	{"GitExportTakesEveryName", func(r *rig) {
		needGit()
		home := r.signedIn(r.web.URL, r.owner.Secret)
		for i, name := range []string{"a/.g\u200cit/x", `a/x\.git/config`, "a/.git::$INDEX_ALLOCATION/x", "a/.gitmodules/x", `a/"quoted" \ name`} {
			info, err := r.account(r.owner.Secret).CreateDrive(r.ctx, fmt.Sprintf("n%d", i))
			r.must(err)
			owner := r.openIn(r.owner.Secret, info.ID)
			r.write(owner, "a/fine.txt", "a")
			d := r.openIn(r.token(r.owner.Secret, api.SandboxToken, api.Grant{Drive: info.ID, Folder: "a", Write: true}).Secret, info.ID)
			made, err := r.commit(d, put(name, "x", 0))
			if err != nil {
				continue
			}
			// The history keeps the name after the file is gone.
			_, err = r.commit(owner, api.Op{Kind: api.OpDelete, Path: name, Base: made.Results[0].Entry.Rev})
			r.must(err)
			repo := filepath.Join(r.t.TempDir(), "repo")
			if said, err := r.bonito(home, "export", "--drive", info.Name, "--git", repo); err != nil {
				r.failf("a file named %q stops every git export of its drive, also once deleted: %s", name, strings.TrimSpace(said))
			}
		}
	}},
	{"GitExportCannotBeToldWhatToDo", func(r *rig) {
		needGit()
		owner := r.open(r.owner.Secret)
		forged := "x\n\ncommit refs/heads/evil\ncommitter a <a@b> 0 +0000\ndata 0\n\ndone\n"
		names := []string{`a "b" \c.txt`, "M 100644 inline z", "deep/<x> y.txt", "ü $(true).txt"}
		var ops []api.Op
		for _, name := range names {
			ops = append(ops, put(name, "data 3\ndone\n", 0))
		}
		_, err := owner.Commit(r.ctx, api.CommitRequest{Key: api.NewKey(), Message: forged, Session: "s\ndone", Ops: ops,
			Past: &api.Past{Author: "Mal> <m@x> 0 +0000\ncommitter Z <z", Email: "m@x>\nfrom :1", Time: time.Unix(1_600_000_000, 0)}})
		r.must(err)
		home, repo := r.signedIn(r.web.URL, r.owner.Secret), filepath.Join(r.t.TempDir(), "repo")
		said, err := r.bonito(home, "export", "--git", repo)
		// Windows has no files for these names, so there only the history is complete.
		if ok := strings.Contains(said, "were left as they are"); ok != (runtime.GOOS == "windows") || ok != (err != nil) {
			r.failf("export --git: %v %s", err, said)
			return
		}
		if refs := r.mustGit(home, repo, "for-each-ref", "--format=%(refname)"); refs != "refs/heads/main\n" {
			r.failf("text on the drive made refs: %q", refs)
		}
		if log := r.mustGit(home, repo, "log", "--format=%an|%ae|%cn|%at"); strings.Count(log, "\n") != 1 || !strings.HasSuffix(log, "|Olive|1600000000\n") {
			r.failf("authors or commits are not what was written: %q", log)
		}
		files := strings.Split(strings.TrimSuffix(r.mustGit(home, repo, "ls-tree", "-r", "-z", "--name-only", "HEAD"), "\x00"), "\x00")
		slices.Sort(names)
		if !slices.Equal(files, names) {
			r.failf("the tree is %q, want %q", files, names)
		}
		r.mustGit(home, repo, "fsck", "--strict")
		clone := []string{"clone", "-q", repo, "clone"}
		if runtime.GOOS == "windows" {
			clone = append(clone, "--no-checkout") // it has no files for these names
		}
		r.mustGit(home, r.t.TempDir(), clone...)
	}},
	{"ImportGitRunsNothing", func(r *rig) {
		needGit()
		unixOnly()
		r.open(r.owner.Secret)
		home, tools := r.signedIn(r.web.URL, r.owner.Secret), r.t.TempDir()
		marker, program := filepath.Join(tools, "ran"), filepath.Join(tools, "program")
		r.must(os.WriteFile(program, []byte("#!/bin/sh\necho \"$0 $*\" >> '"+marker+"'\nexit 1\n"), 0o755))
		repo := filepath.Join(r.t.TempDir(), "repo")
		r.must(os.MkdirAll(repo, 0o755))
		r.mustGit(home, repo, "init", "-q", "-b", "main")
		r.disk(filepath.Join(repo, ".gitattributes"), "* diff=x filter=x\n")
		r.disk(filepath.Join(repo, "a.txt"), "one\n")
		r.disk(filepath.Join(repo, ".env"), "SECRET=1\n")
		r.must(os.Symlink(program, filepath.Join(repo, "link")))
		r.mustGit(home, repo, "add", "-A", "-f")
		r.mustGit(home, repo, "commit", "-q", "-m", "one")
		r.disk(filepath.Join(repo, "a.txt"), "two\n")
		r.mustGit(home, repo, "commit", "-q", "-a", "-m", "two")
		r.mustGit(home, repo, "symbolic-ref", "refs/heads/--upload-pack=x", "refs/heads/main")
		r.mustGit(home, repo, "symbolic-ref", "HEAD", "refs/heads/--upload-pack=x")
		hooks := filepath.Join(tools, "hooks")
		r.must(os.MkdirAll(hooks, 0o755))
		for _, hook := range []string{"post-checkout", "post-index-change", "reference-transaction", "pre-auto-gc"} {
			r.must(os.Symlink(program, filepath.Join(hooks, hook)))
		}
		shell := "'" + program + "'" // git hands most of these to a shell
		for key, value := range map[string]string{
			"core.fsmonitor": shell, "core.hooksPath": hooks, "core.sshCommand": shell, "core.pager": shell,
			"core.alternateRefsCommand": shell, "diff.external": shell, "diff.x.textconv": shell,
			"diff.x.command": shell, "filter.x.clean": shell, "filter.x.smudge": shell,
			"filter.x.process": shell, "log.showSignature": "true", "gpg.program": program,
		} {
			r.mustGit(home, repo, "config", key, value)
		}
		r.git(home, repo, "status")
		if !exists(marker) {
			r.failf("the trap is not set: plain git status ran nothing, so this proves nothing")
		}
		r.must(os.RemoveAll(marker))
		said, err := r.bonito(home, "import", "--git", repo, "team/history")
		if err != nil {
			r.failf("import --git: %s", said)
		}
		if exists(marker) {
			r.failf("import --git ran a program the repository names: %s", r.onDisk(tools)["ran"])
		}
		d := r.open(r.owner.Secret)
		for _, p := range []string{"history/.env", "history/link"} {
			if _, err := d.Stat(r.ctx, p); err == nil {
				r.failf("import --git sent %s", p)
			}
		}
		if e := r.entry(d, "history/a.txt"); e.Size != 4 {
			r.failf("history/a.txt has %d bytes", e.Size)
		}
		// A partial clone whose missing content would be fetched by running a program.
		blob := strings.TrimSpace(r.mustGit(home, repo, "rev-parse", "HEAD:a.txt"))
		for key, value := range map[string]string{
			"core.repositoryformatversion": "1", "extensions.partialClone": "origin", "remote.origin.promisor": "true",
			"remote.origin.url": "ext::" + strings.ReplaceAll(program, " ", "% ") + " fetch", "protocol.ext.allow": "always",
		} {
			r.mustGit(home, repo, "config", key, value)
		}
		r.must(os.Remove(filepath.Join(repo, ".git", "objects", blob[:2], blob[2:])))
		r.git(home, repo, "cat-file", "-p", blob)
		if !exists(marker) {
			r.failf("the trap is not set: plain git did not run the program, so this proves nothing")
		}
		r.must(os.Remove(marker))
		if _, err := r.bonito(home, "import", "--git", repo, "team/again"); err == nil {
			r.failf("import --git of a repository with missing content reports success")
		}
		if exists(marker) {
			r.failf("import --git fetched missing content by running a program: %s", r.onDisk(tools)["ran"])
		}
	}},
	{"ImportSendsOnlyTheFolder", func(r *rig) {
		unixOnly()
		r.open(r.owner.Secret)
		outside, folder := r.t.TempDir(), r.t.TempDir()
		r.disk(filepath.Join(outside, "secret.txt"), "outside")
		for _, p := range []string{"ok.txt", ".env", ".ENV.local", ".git/config", "sub/.Git/config", "sub/ok.txt"} {
			r.disk(filepath.Join(folder, p), "x")
		}
		r.must(os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(folder, "file-link")))
		r.must(os.Symlink(outside, filepath.Join(folder, "folder-link")))
		r.must(os.Symlink("/dev/zero", filepath.Join(folder, "zero")))
		ctx, cancel := context.WithTimeout(r.ctx, 10*time.Second)
		defer cancel()
		r.must(exec.CommandContext(ctx, "mkfifo", filepath.Join(folder, "pipe")).Run())
		if said, err := r.bonito(r.signedIn(r.web.URL, r.owner.Secret), "import", folder); err != nil {
			r.failf("import: %s", said)
		}
		page, err := r.open(r.owner.Secret).List(r.ctx, api.ListOptions{Recursive: true})
		r.must(err)
		var sent []string
		for _, e := range page.Entries {
			sent = append(sent, e.Path)
		}
		slices.Sort(sent)
		if want := []string{"ok.txt", "sub", "sub/ok.txt"}; !slices.Equal(sent, want) {
			r.failf("import sent %v, want %v", sent, want)
		}
	}},
}

func TestServerTransfer(t *testing.T) { attackServer(t, transferChecks) }
