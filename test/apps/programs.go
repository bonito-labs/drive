//go:build unix

package apps

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

func long(name string, limit time.Duration, work, verify func(*C)) *check {
	return &check{name: name, limit: limit, work: work, verify: verify}
}

// sample makes a small tree with what copy tools must keep.
func (c *C) sample(dir string) map[string]string {
	old := time.Date(2005, 4, 7, 12, 0, 0, 0, time.UTC)
	for _, sub := range []string{"sub/deeper", "empty"} {
		c.Must(os.MkdirAll(filepath.Join(dir, sub), 0o755))
	}
	for name, data := range map[string][]byte{
		"a.txt": []byte("alpha\n"), "sub/b.bin": random(1<<20 + 5), "sub/deeper/c": nil,
		"sub/name with spaces é.txt": []byte("spaces\n"), "run.sh": []byte("#!/bin/sh\necho ok\n"),
	} {
		p := filepath.Join(dir, name)
		c.Must(os.WriteFile(p, data, 0o644))
		c.Must(os.Chtimes(p, old, old))
	}
	c.Must(os.Chmod(filepath.Join(dir, "run.sh"), 0o755))
	c.Must(os.Symlink("a.txt", filepath.Join(dir, "link")))
	return c.tree(dir)
}

// copies checks a tool that copies trees, into the folder and out again.
func copies(name, tool string, copyTree func(c *C, bin, from, to string)) *check {
	return long(name, 2*time.Minute, func(c *C) {
		bin := c.Look(tool)
		src := filepath.Join(c.Scratch, "src")
		want := c.sample(src)
		copyTree(c, bin, src, c.Path("in"))
		c.SameTree("the copy in the folder", c.tree(c.Path("in")), want)
		c.sameTimes(src, c.Path("in"))
		out := filepath.Join(c.Scratch, "out")
		copyTree(c, bin, c.Path("in"), out)
		c.SameTree("the copy back out", c.tree(out), want)
		c.sameTimes(src, out)
		c.WantTree("in")
	}, nil)
}

func (c *C) sameTimes(a, b string) {
	for _, name := range []string{"a.txt", "sub/b.bin", "run.sh"} {
		x, err := os.Stat(filepath.Join(a, name))
		c.Must(err)
		y, err := os.Stat(filepath.Join(b, name))
		c.Must(err)
		if x.ModTime().Sub(y.ModTime()).Abs() >= 2*time.Second {
			c.Errorf("%s: the modification time became %s, was %s", name, y.ModTime().UTC(), x.ModTime().UTC())
		}
	}
}

func editor(name string, args ...string) *check {
	return long(name, time.Minute, func(c *C) {
		bin := c.Look(name)
		text := strings.Repeat("alpha beta\n", 2000)
		c.Write("doc.txt", []byte(text))
		// Both ways vim saves: rename the old file away, or copy it.
		for i, mode := range []string{"no", "yes"} {
			old := c.Read("doc.txt")
			from, to := []string{"alpha", "gamma"}[i], []string{"gamma", "delta"}[i]
			argv := slices.Concat([]string{bin}, args, []string{
				"-c", "set nocompatible backup writebackup swapfile backupskip= backupcopy=" + mode,
				"-c", "%s/" + from + "/" + to + "/", "-c", "wq", "doc.txt"})
			c.Cmd(argv...)
			c.Same("doc.txt", bytes.ReplaceAll(old, []byte(from), []byte(to)))
			c.Same("doc.txt~", old)
			c.remove("doc.txt~")
		}
		c.WantFile("doc.txt", []byte(strings.ReplaceAll(text, "alpha", "delta")))
		c.WantNames("", "doc.txt")
	}, nil)
}

func (c *C) git(dir string, args ...string) string {
	return c.Cmd(append([]string{c.Look("git"), "-C", dir}, args...)...)
}

func (c *C) clean(dir string) {
	if out := c.git(dir, "status", "--porcelain"); out != "" {
		c.Fatalf("git status is not clean: %.300s", out)
	}
}

func rg(c *C) string {
	app := "/Applications/Visual Studio Code.app/Contents/Resources/app/node_modules*/@vscode/"
	return c.Look("rg", app+"ripgrep*/bin/rg", app+"ripgrep*/bin/*/rg")
}

func (c *C) sql(db, statements string) string {
	return strings.TrimSpace(c.Cmd(c.Look("sqlite3"), "-batch", db, statements))
}

func (c *C) intact(db string, rows int) {
	if got := c.sql(db, "pragma integrity_check; select count(*) from t;"); got != "ok\n"+strconv.Itoa(rows) {
		c.Fatalf("integrity check and row count give %q, want ok and %d", got, rows)
	}
}

const fill = "with recursive n(i) as (select 1 union all select i+1 from n where i<%d) insert into t select i, hex(randomblob(100)) from n;"

const pythonWrite = `
import csv, json, shelve, zipfile
doc = {"name": "bonito", "list": list(range(1000)), "text": "café"}
with open("doc.json", "w", encoding="utf-8") as f: json.dump(doc, f)
with open("rows.csv", "w", newline="") as f: csv.writer(f).writerows([i, "a,b", 'q"uote', "two\nlines"] for i in range(500))
with zipfile.ZipFile("a.zip", "w", zipfile.ZIP_DEFLATED) as z:
    for i in range(50): z.writestr("m/%d.txt" % i, "member %d\n" % i * 100)
with zipfile.ZipFile("a.zip", "a") as z: z.writestr("late.txt", "appended")
with shelve.open("shelf") as s:
    for i in range(300): s[str(i)] = {"i": i, "pad": "x" * 200}
with shelve.open("shelf") as s: del s["7"]; s["8"] = "changed"
`

const pythonRead = `
import csv, json, shelve, zipfile
assert json.load(open("doc.json", encoding="utf-8"))["list"] == list(range(1000))
rows = list(csv.reader(open("rows.csv", newline="")))
assert len(rows) == 500 and rows[499] == ["499", "a,b", 'q"uote', "two\nlines"], rows[-1]
with zipfile.ZipFile("a.zip") as z:
    assert z.testzip() is None and len(z.namelist()) == 51 and z.read("late.txt") == b"appended"
with shelve.open("shelf", "r") as s:
    assert len(s) == 299 and s["8"] == "changed" and s["299"]["i"] == 299
print("ok")
`

func (c *C) python(script string) {
	c.Cmd(c.Look("python3"), "-I", "-c", script)
}

const npmUse = `const a=require("alpha"),b=require("beta"),g=require("gamma"); if (a+b+g !== "alphabetagamma") process.exit(1); console.log("ok")`

func (c *C) npmRun() {
	node := c.Look("node")
	if out := c.Cmd(node, "-e", npmUse); out != "ok\n" {
		c.Fatalf("node printed %q", out)
	}
	if out := c.Cmd(c.Path("node_modules/.bin/alpha-tool")); out != "tool ran\n" {
		c.Fatalf("the installed tool printed %q", out)
	}
}

func npm(c *C) {
	bin := c.Look("npm")
	c.Look("node")
	var tarballs []string
	for _, name := range []string{"alpha", "beta", "gamma"} {
		src := filepath.Join(c.Scratch, "pkg", name)
		c.Must(os.MkdirAll(filepath.Join(src, "lib"), 0o755))
		manifest := fmt.Sprintf(`{"name":%q,"version":"1.0.0","main":"index.js"`, name)
		if name == "alpha" {
			manifest += `,"bin":{"alpha-tool":"tool.js"}`
			c.Must(os.WriteFile(filepath.Join(src, "tool.js"), []byte("#!/usr/bin/env node\nconsole.log('tool ran')\n"), 0o755))
		}
		c.Must(os.WriteFile(filepath.Join(src, "package.json"), []byte(manifest+"}"), 0o644))
		c.Must(os.WriteFile(filepath.Join(src, "index.js"), fmt.Appendf(nil, "module.exports=%q\n", name), 0o644))
		for i := range 60 {
			c.Must(os.WriteFile(filepath.Join(src, "lib", fmt.Sprintf("m%d.js", i)), fmt.Appendf(nil, "module.exports=%d\n", i), 0o644))
		}
		pack := c.command(context.Background(), bin, "pack", "--silent", "--pack-destination", c.Scratch)
		pack.Dir = src
		tarballs = append(tarballs, filepath.Join(c.Scratch, strings.TrimSpace(c.RunCmd(pack))))
	}
	c.Write("package.json", []byte(`{"name":"app","version":"1.0.0","private":true}`))
	c.Cmd(append([]string{bin, "install", "--offline", "--no-audit", "--no-fund", "--loglevel=error"}, tarballs...)...)
	c.npmRun()
	// A second install over an existing tree renames packages about.
	c.Cmd(bin, "uninstall", "--offline", "--no-audit", "--no-fund", "beta")
	c.Cmd(bin, "install", "--offline", "--no-audit", "--no-fund", tarballs[1])
	c.npmRun()
	c.WantTree("node_modules")
}

const clipSeconds = 6

func (c *C) frame(ffmpeg, clip, at string) string {
	return sum([]byte(c.Cmd(ffmpeg, "-v", "error", "-nostdin", "-ss", at, "-i", clip, "-frames:v", "1", "-f", "rawvideo", "-pix_fmt", "rgb24", "-")))
}

func media(c *C) {
	ffmpeg, ffprobe := c.Look("ffmpeg"), c.Look("ffprobe")
	c.Cmd(ffmpeg, "-v", "error", "-nostdin", "-f", "lavfi", "-i", "testsrc=size=640x360:rate=30", "-f", "lavfi", "-i", "sine=frequency=440",
		"-t", strconv.Itoa(clipSeconds), "-c:v", "mpeg4", "-q:v", "3", "-c:a", "aac", "-movflags", "+faststart", "clip.mp4")
	local := filepath.Join(c.Scratch, "clip.mp4")
	data := c.Read("clip.mp4")
	c.Must(os.WriteFile(local, data, 0o644))
	got := strings.TrimSpace(c.Cmd(ffprobe, "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0", "clip.mp4"))
	if d, err := strconv.ParseFloat(got, 64); err != nil || d < clipSeconds-0.5 || d > clipSeconds+0.5 {
		c.Fatalf("ffprobe reports a duration of %q", got)
	}
	for _, at := range []string{"4.5", "0.5", "3"} {
		if c.frame(ffmpeg, "clip.mp4", at) != c.frame(ffmpeg, local, at) {
			c.Fatalf("the frame at %s s differs from the same clip on the local disk", at)
		}
	}
	c.Cmd(ffmpeg, "-v", "error", "-nostdin", "-i", "clip.mp4", "-f", "null", "-")
	c.WantFile("clip.mp4", data)
}

func goBuild(c *C) {
	goBin := c.Look("go")
	c.mkdir("hello")
	c.Write("go.mod", []byte("module example.invalid/m\n\ngo 1.22\n"))
	c.Write("hello/hello.go", []byte("package hello\n\nconst Text = \"built in the folder\"\n"))
	c.Write("main.go", []byte("package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.invalid/m/hello\"\n)\n\nfunc main() { fmt.Print(hello.Text) }\n"))
	cache, err := exec.Command(goBin, "env", "GOCACHE").Output()
	c.Must(err)
	cmd := c.command(context.Background(), goBin, "build", "-o", "prog", ".")
	cmd.Env = append(cmd.Env, "GOCACHE="+strings.TrimSpace(string(cache)), "GOPATH="+filepath.Join(c.Scratch, "gopath"),
		"GOENV=off", "GOTOOLCHAIN=local", "GOFLAGS=-buildvcs=false", "GOPROXY=off", "CGO_ENABLED=0", "GOTELEMETRY=off")
	c.RunCmd(cmd)
	if out := c.Cmd(c.Path("prog")); out != "built in the folder" {
		c.Fatalf("the program printed %q", out)
	}
	c.WantTree("")
}

func curlResume(c *C) {
	curl := c.Look("curl")
	data := random(8 << 20)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	c.Must(err)
	defer listener.Close()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "file", time.Time{}, bytes.NewReader(data))
	})}
	go server.Serve(listener)
	url := "http://" + listener.Addr().String() + "/file"
	c.Cmd(curl, "-q", "-sS", "--noproxy", "*", "--range", "0-3000000", "-o", "file", url)
	c.Same("file", data[:3000001])
	out := c.Cmd(curl, "-q", "-sS", "--noproxy", "*", "-C", "-", "-o", "file", "-w", "%{http_code} %{size_download}", url)
	if want := fmt.Sprintf("206 %d", len(data)-3000001); out != want {
		c.Errorf("the resumed download was %q, want %q", out, want)
	}
	c.WantFile("file", data)
}

func tailFollow(c *C) {
	tail := c.Look("tail")
	c.Write("log", []byte("first\n"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := c.command(ctx, tail, "-f", "log")
	out, err := cmd.StdoutPipe()
	c.Must(err)
	c.Must(cmd.Start())
	defer func() { cancel(); cmd.Wait() }()
	lines := make(chan string)
	go func() {
		for s := bufio.NewScanner(out); s.Scan(); {
			lines <- s.Text()
		}
		close(lines)
	}()
	all := "first\n"
	expect := func(want string) {
		c.Step("wait for %q from tail", want)
		select {
		case got := <-lines:
			if got != want {
				c.Fatalf("tail -f printed %q, want %q", got, want)
			}
		case <-time.After(10 * time.Second):
			c.Fatalf("tail -f did not show the line %q within 10 s", want)
		}
	}
	expect("first")
	for i := range 5 {
		line := "appended " + strconv.Itoa(i)
		f := c.open("log", os.O_WRONLY|os.O_APPEND)
		c.write(f, []byte(line+"\n"))
		c.Must(f.Close())
		all += line + "\n"
		expect(line)
	}
	c.WantFile("log", []byte(all))
}

func programChecks() []*check {
	return []*check{
		editor("vim", "-N", "-u", "NONE", "-i", "NONE", "-es"),
		editor("nvim", "--headless", "-u", "NONE", "-i", "NONE"),
		long("git", 5*time.Minute, func(c *C) {
			git := c.Look("git")
			c.Cmd(git, "init", "-q", "repo")
			repo := c.Path("repo")
			for i := range 300 {
				c.mkdir(fmt.Sprintf("repo/d%d", i%7))
				c.Write(fmt.Sprintf("repo/d%d/f%d.txt", i%7, i), fmt.Appendf(nil, "file %d\n", i))
			}
			c.git(repo, "add", ".")
			c.git(repo, "commit", "-qm", "one")
			c.clean(repo)
			c.git(repo, "checkout", "-qb", "topic")
			c.Write("repo/d0/f0.txt", []byte("changed\n"))
			if got := c.git(repo, "status", "--porcelain"); got != " M d0/f0.txt\n" {
				c.Fatalf("git status after one edit: %q", got)
			}
			c.git(repo, "commit", "-qam", "two")
			c.git(repo, "checkout", "-q", "main")
			c.Same("repo/d0/f0.txt", []byte("file 0\n"))
			c.git(repo, "merge", "-q", "topic")
			c.git(repo, "gc", "-q")
			c.git(repo, "fsck", "--full", "--strict")
			c.clean(repo)
			out := filepath.Join(c.Scratch, "clone-out")
			c.Cmd(git, "clone", "-q", "--no-local", repo, out)
			c.Cmd(git, "clone", "-q", "--no-local", out, "clone-back")
			c.clean(c.Path("clone-back"))
			c.SameTree("the clone back into the folder", c.workTree("clone-back"), c.workTree("repo"))
			c.WantTree("repo/d3")
		}, func(c *C) {
			for _, repo := range []string{"repo", "clone-back"} {
				c.git(c.Path(repo), "fsck", "--full")
				c.clean(c.Path(repo))
			}
		}),
		long("git-outer", 2*time.Minute, func(c *C) {
			c.mkdir("sub")
			for i := range 100 {
				c.Write(fmt.Sprintf("sub/f%d", i), fmt.Appendf(nil, "%d\n", i))
			}
			c.outer(true)
		}, func(c *C) { c.outer(false) }),
		long("ripgrep", 2*time.Minute, func(c *C) {
			bin := rg(c)
			var hits []string
			for i := range 400 {
				dir := fmt.Sprintf("d%d/e%d", i%5, i%3)
				c.mkdir(dir)
				name := fmt.Sprintf("%s/f%d.txt", dir, i)
				text := strings.Repeat("hay hay hay\n", i%50)
				if i%7 == 0 {
					text += "the needle is here\n"
					hits = append(hits, name)
				}
				c.Write(name, []byte(text))
			}
			slices.Sort(hits)
			for _, argv := range [][]string{{bin, "--no-ignore", "--hidden", "--no-config", "-l", "needle", "."}, {c.Look("grep"), "-rl", "needle", "."}} {
				var got []string
				for _, line := range strings.Fields(c.Cmd(argv...)) {
					got = append(got, strings.TrimPrefix(line, "./"))
				}
				slices.Sort(got)
				if !slices.Equal(got, hits) {
					c.Errorf("%s found %d files, want %d", filepath.Base(argv[0]), len(got), len(hits))
				}
			}
			c.WantTree("")
		}, nil),
		long("sqlite-journal", 2*time.Minute, func(c *C) {
			c.sql("db", "create table t(i integer primary key, v); "+fmt.Sprintf(fill, 3000))
			for range 20 {
				c.sql("db", "insert into t(v) values ('one more');")
			}
			c.sql("db", "update t set v='changed' where i%3=0; delete from t where i<=100; vacuum;")
			c.intact("db", 2920)
		}, func(c *C) { c.intact("db", 2920) }),
		long("sqlite-wal", 2*time.Minute, func(c *C) {
			c.sql("db", "create table t(i, v);")
			out, stderr, err := c.Try(c.Look("sqlite3"), "-batch", "db", "pragma journal_mode=wal; "+fmt.Sprintf(fill, 2000))
			switch mode := strings.TrimSpace(out); {
			case err != nil:
				c.Notef("WAL is refused: %s", strings.TrimSpace(stderr))
				c.intact("db", 0)
			case mode != "wal":
				c.Notef("WAL is not available; the journal mode stays %q", mode)
				c.intact("db", 2000)
			default:
				c.sql("db", fmt.Sprintf(fill, 500))
				c.intact("db", 2500)
			}
			c.Write("rows", []byte(c.sql("db", "select count(*) from t;")))
		}, func(c *C) {
			rows, err := strconv.Atoi(string(c.Read("rows")))
			c.Must(err)
			c.intact("db", rows)
		}),
		long("sqlite-kill", 2*time.Minute, func(c *C) {
			c.sql("db", "create table t(i, v); "+fmt.Sprintf(fill, 1000))
			ready := filepath.Join(c.Scratch, "ready")
			os.Remove(ready)
			cmd := c.command(context.Background(), c.Look("sqlite3"), "-batch", "db")
			in, err := cmd.StdinPipe()
			c.Must(err)
			cmd.Stderr = os.Stderr
			c.Must(cmd.Start())
			// A small cache pushes uncommitted pages into the database file.
			fmt.Fprintf(in, "pragma cache_size=10;\nbegin;\nupdate t set v='half done';\n"+fill+"\n.shell touch '%s'\n", 5000, ready)
			c.Step("wait for the open transaction")
			for {
				if _, err := os.Stat(ready); err == nil {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			c.Must(cmd.Process.Kill())
			cmd.Wait()
			c.intact("db", 1000)
			if got := c.sql("db", "select count(*) from t where v='half done';"); got != "0" {
				c.Fatalf("%s rows of the killed transaction are visible", got)
			}
			c.sql("db", "insert into t values (0, 'after');")
			c.intact("db", 1001)
		}, func(c *C) { c.intact("db", 1001) }),
		long("python", 2*time.Minute, func(c *C) {
			c.python(pythonWrite)
			c.python(pythonRead)
			c.WantTree("")
		}, func(c *C) { c.python(pythonRead) }),
		long("npm-install", 4*time.Minute, npm, func(c *C) { c.npmRun() }),
		copies("tar", "tar", func(c *C, bin, from, to string) {
			archive := filepath.Join(c.Scratch, "a.tar")
			c.Cmd(bin, "-cf", archive, "-C", from, ".")
			c.Must(os.MkdirAll(to, 0o755))
			c.Cmd(bin, "-xf", archive, "-C", to)
		}),
		long("zip", 2*time.Minute, func(c *C) {
			zipBin, unzip := c.Look("zip"), c.Look("unzip")
			src := filepath.Join(c.Scratch, "src")
			want := c.sample(src)
			pack := c.command(context.Background(), zipBin, "-qry", c.Path("a.zip"), ".")
			pack.Dir = src
			c.RunCmd(pack)
			z, err := zip.OpenReader(c.Path("a.zip"))
			c.Must(err)
			c.Must(z.Close())
			c.Cmd(unzip, "-q", "a.zip", "-d", "in")
			c.SameTree("the unpacked zip", c.tree(c.Path("in")), want)
			c.WantTree("")
		}, nil),
		copies("rsync", "rsync", func(c *C, bin, from, to string) {
			c.Cmd(bin, "-a", from+"/", to+"/")
			// What it just copied must now look up to date to it.
			if again := c.Cmd(bin, "-a", "--stats", from+"/", to+"/"); strings.Contains(again, "files transferred: 0") == false {
				c.Errorf("a second rsync copies again: %s", strings.TrimSpace(again))
			}
		}),
		copies("cp", "cp", func(c *C, bin, from, to string) { c.Cmd(bin, "-Rp", from, to) }),
		copies("ditto", "ditto", func(c *C, bin, from, to string) { c.Cmd(bin, from, to) }),
		long("finder-copy", 2*time.Minute, func(c *C) {
			if runtime.GOOS != "darwin" {
				c.Skipf("the Finder is on macOS only")
			}
			if os.Getenv(envFinder) == "" {
				c.Skipf("drives the person's own Finder; run with -apps.finder to include it")
			}
			src := filepath.Join(c.Scratch, "source")
			want := c.sample(src)
			c.mkdir("in")
			script := `on run argv
with timeout of 90 seconds
tell application "Finder" to duplicate (POSIX file (item 1 of argv) as alias) to (POSIX file (item 2 of argv) as alias)
end timeout
end run`
			// Not appEnv: the Finder is the running one of this login.
			c.RunCmd(exec.Command(c.Look("osascript"), "-e", script, src, c.Path("in")))
			c.SameTree("the Finder copy", c.tree(c.Path("in/source")), want)
			c.WantTree("in")
		}, nil),
		long("ffmpeg", 2*time.Minute, media, nil),
		long("go-build", 5*time.Minute, goBuild, nil),
		long("curl-resume", time.Minute, curlResume, nil),
		long("tail-follow", time.Minute, tailFollow, nil),
	}
}

// workTree is a checkout without the repository itself.
func (c *C) workTree(rel string) map[string]string {
	all := c.tree(c.Path(rel))
	for name := range all {
		if name == ".git" || strings.HasPrefix(name, ".git/") {
			delete(all, name)
		}
	}
	return all
}

// outer runs git in a repository around the folder under test. The repository
// itself is on the local disk, so nothing is written outside that folder.
func (c *C) outer(create bool) {
	git := c.Look("git")
	// The check's folder is <dir>/<run>/<check>, and <dir> may be the mount.
	dir := filepath.Dir(filepath.Dir(c.Root))
	work := filepath.Dir(dir)
	only, err := filepath.Rel(work, c.Root)
	c.Must(err)
	only = ":(top)" + only
	repo := filepath.Join(filepath.Dir(c.Scratch), "outer.git")
	run := func(args ...string) string {
		return c.Cmd(append([]string{git, "--git-dir=" + repo, "--work-tree=" + work}, args...)...)
	}
	if create {
		c.Cmd(git, "init", "-q", "--bare", repo)
		if got := run("status", "--porcelain", "--untracked-files=all", "--", only); strings.Count(got, "\n") != 100 {
			c.Fatalf("git status outside sees %d new files, want 100", strings.Count(got, "\n"))
		}
		run("add", "--", only)
		run("commit", "-qm", "outer")
	}
	if got := run("status", "--porcelain", "--untracked-files=all", "--", only); got != "" {
		c.Fatalf("git status outside is not clean: %.300s", got)
	}
}
