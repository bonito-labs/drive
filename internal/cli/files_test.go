package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

type rig struct {
	t     *testing.T
	mem   *apitest.Mem
	drive api.Drive // what the commands get
	seed  api.Drive
}

func newRig(t *testing.T) *rig {
	mem := apitest.NewMem("x")
	r := &rig{t: t, mem: mem, seed: mem.Open(apitest.Grant{Actor: api.Actor{User: "u1", Name: "Ann", Label: "laptop"}})}
	r.drive = mem.Open(apitest.Grant{Actor: api.Actor{User: "u2", Name: "Bo"}})
	old := openDrive
	openDrive = func(context.Context, Env, string) (api.Drive, error) { return r.drive, nil }
	t.Cleanup(func() { openDrive = old })
	return r
}

func (r *rig) readOnly() {
	r.drive = r.mem.Open(apitest.Grant{Actor: api.Actor{User: "u3", Name: "Cy"}, ReadOnly: true})
}

func (r *rig) cli(stdin string, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	env := Env{Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errOut, Getenv: func(k string) string {
		if k == "BONITO_SESSION" {
			return "s-1"
		}
		return ""
	}}
	status := run(r.t.Context(), env, args)
	return status, out.String(), errOut.String()
}

func (r *rig) write(path, text string) api.Entry {
	r.t.Helper()
	content, err := api.Upload(r.t.Context(), r.seed, strings.NewReader(text))
	if err != nil {
		r.t.Fatal(err)
	}
	var base int64
	if e, err := r.seed.Stat(r.t.Context(), path); err == nil {
		base = e.Rev
	}
	done, err := r.seed.Commit(r.t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: path, Base: base, Content: content}}})
	if err != nil {
		r.t.Fatal(err)
	}
	return done.Results[0].Entry
}

func (r *rig) read(path string) string {
	r.t.Helper()
	e, err := r.seed.Stat(r.t.Context(), path)
	if err != nil {
		r.t.Fatalf("%s: %v", path, err)
	}
	data, err := apitest.ReadAll(r.t.Context(), r.seed, e.ID, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(data)
}

// expect runs a command and checks its status, all of stdout and a part of stderr.
func (r *rig) expect(status int, stdout, stderr string, args ...string) {
	r.t.Helper()
	got, out, errOut := r.cli("", args...)
	if got != status || out != stdout || !strings.Contains(errOut, stderr) || stderr == "" && errOut != "" {
		r.t.Errorf("%q: status %d, stdout %q, stderr %q", args, got, out, errOut)
	}
}

func TestReadCommands(t *testing.T) {
	r := newRig(t)
	r.write("docs/a.md", "one\nTwo\nthree\nfour\ntwo again\nsix\n")
	r.write("docs/b.txt", "two\r\n")
	r.write("img.bin", "two\x00")
	r.write("z.md", "zed")

	r.expect(0, "docs/\nimg.bin\nz.md\n", "", "ls")
	r.expect(0, "a.md\nb.txt\n", "", "ls", "./docs/")
	r.expect(0, "docs/\ndocs/a.md\ndocs/b.txt\nimg.bin\nz.md\n", "", "ls", "/", "-r")
	r.expect(0, "docs/a.md\n", "", "ls", "docs/a.md")
	r.expect(3, "", "nope: There is nothing there.", "ls", "nope")
	r.expect(2, "", `there is no "--bad" option`, "ls", "--bad")
	r.expect(3, "", "-x:", "ls", "--", "-x")

	r.expect(0, "docs/a.md\nz.md\n", "", "find", "*.md")
	r.expect(0, "docs/a.md\n", "", "find", "*.md", "docs")
	r.expect(0, "docs/\n", "", "find", "--folders", "doc*")
	r.expect(1, "", "", "find", "*.go")

	r.expect(0, "zedtwo\r\n", "", "cat", "z.md", "docs/b.txt")
	r.expect(0, "Two\nthree\n", "", "cat", "docs/a.md", "--lines", "2:3")
	r.expect(0, "one\n", "", "cat", "--lines=:1", "docs/a.md")
	r.expect(0, "six\n", "", "cat", "--lines", "6:", "docs/a.md")
	r.expect(0, "ne\n", "", "cat", "--bytes", "1-3", "docs/a.md")
	r.expect(0, "ed", "", "cat", "--bytes", "1-", "z.md")
	r.expect(0, "ed", "", "cat", "--bytes", "-2", "z.md")
	r.expect(0, "zed", "", "cat", "--bytes", "-20", "z.md")
	r.expect(0, "", "", "cat", "--bytes", "9-", "z.md")
	r.expect(2, "", "--bytes needs", "cat", "--bytes", "3-1", "z.md")
	r.expect(2, "", "--lines needs", "cat", "--lines", "3", "z.md")
	r.expect(1, "", "docs is a folder", "cat", "docs")
	r.expect(3, "", "no:", "cat", "no")

	skipped := "1 file is not text"
	r.expect(0, "docs/a.md:2:Two\ndocs/a.md:5:two again\ndocs/b.txt:1:two\n", skipped, "grep", "two", "-i")
	r.expect(0, "docs/a.md-1-one\ndocs/a.md:2:Two\ndocs/a.md-3-three\ndocs/a.md-4-four\ndocs/a.md:5:two again\ndocs/a.md-6-six\n--\ndocs/b.txt:1:two\n",
		skipped, "grep", "-i", "-C", "2", "two")
	r.expect(2, "", "there is no", "grep", "-C1", "x")
	r.expect(2, "", "-C needs", "grep", "-c", "-C=-1", "x")
	r.expect(2, "", "-C needs", "grep", "-l", "-C=-1", "x")
}

func TestGrep(t *testing.T) {
	r := newRig(t)
	r.write("a.md", "k1\nk2\nx\ny\nz\nk3\n")
	r.write("sub/b.md", "k4\n")
	r.write("sub/c.txt", "k5 (.)\n")

	// Matches that touch share one group; matches far apart do not.
	r.expect(0, "a.md:1:k1\na.md:2:k2\na.md-3-x\n--\na.md-5-z\na.md:6:k3\n", "", "grep", "-C", "1", "k[123]")
	r.expect(0, "a.md\nsub/b.md\nsub/c.txt\n", "", "grep", "-l", "k")
	r.expect(0, "a.md:3\nsub/b.md:1\n", "", "grep", "-c", "-g", "*.md", "k")
	r.expect(0, "a.md:1:k1\na.md:2:k2\n", "", "grep", "--limit", "2", "k")
	r.expect(0, "sub/b.md:1:k4\n", "", "grep", "k", "sub/b.md")
	r.expect(0, "sub/c.txt:1:k5 (.)\n", "", "grep", "-F", "(.)", "sub")
	r.expect(1, "", "", "grep", "absent")
	r.expect(3, "", "gone:", "grep", "k", "gone")
	r.expect(1, "", "not valid", "grep", "(")

	r.drive = pages{r.drive}
	r.expect(0, "a.md:1:k1\na.md:2:k2\na.md:6:k3\nsub/b.md:1:k4\nsub/c.txt:1:k5 (.)\n", "", "grep", "k")
	r.expect(0, "a.md:1:k1\na.md:2:k2\na.md:6:k3\n", "", "grep", "--limit", "3", "k")
	r.expect(0, "sub/c.txt:1:k5 (.)\n", "", "grep", "k", "sub/c.txt")
}

func TestSearch(t *testing.T) {
	r := newRig(t)
	r.write("notes/plan.md", "# Plan\nThe launch waits for the billing review.\n")
	r.write("notes/bill.md", "  billing\n")
	r.write("x/launch.md", "launch\n")
	r.write("scan.pdf", "%PDF-1.4 nothing")
	r.expect(0, "notes/plan.md\n  2: The launch waits for the billing review.\n", "1 file could not be read", "search", "--limit", "1", "billing review")
	r.expect(0, "notes/plan.md\n  2: The launch waits for the billing review.\n", "2 more match", "search", "launch", "billing", "--limit", "1")
	r.expect(0, "notes/bill.md\n  1: billing\n", "", "search", "--in", "notes", "-g", "*.md", "--", "billing", "-launch")
	r.expect(1, "", "", "search", "--in", "notes", "absent")
	r.expect(2, "", "bonito grep", "search", "--in", "x/launch.md", "launch")
	r.expect(3, "", "none:", "search", "--in", "none", "x")
	r.expect(2, "", "--limit", "search", "--limit", "0", "x")
	r.expect(2, "", "word", "search")
	r.expect(1, "", "Type a word", "search", "?")
	if status, out, _ := r.cli("", "search", "--json", "--in", "x", "launch"); status != 0 || !strings.Contains(out, `"lines":[{"line":1,"text":"launch"}]`) {
		t.Errorf("status %d, %q", status, out)
	}
}

// pages caps every page at two, as a busy server may.
type pages struct{ api.Drive }

func (p pages) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	opt.Limit = 2
	return p.Drive.List(ctx, opt)
}

func (p pages) Grep(ctx context.Context, opt api.GrepOptions) (api.GrepPage, error) {
	opt.Limit = 2
	return p.Drive.Grep(ctx, opt)
}

func TestLsPagesAndPast(t *testing.T) {
	r := newRig(t)
	for _, name := range []string{"d/a", "d/b", "d/c", "d/e", "d/f"} {
		r.write(name, name)
	}
	r.drive = pages{r.drive}
	r.expect(0, "a\nb\nc\ne\nf\n", "", "ls", "d")
	r.expect(0, "d/a\nd/b\nd/c\nd/e\nd/f\n", "", "find", "d/*")
}

func TestListingAcrossRenames(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"ls", []string{"ls", "d"}, "b\nc\nd\ne\n"},
		{"find", []string{"find", "d/*"}, "d/b\nd/c\nd/d\nd/e\n"},
		{"past", []string{"ls", "--as-of", "3", "d"}, "b\nc\nd\n"},
		{"future", []string{"ls", "--as-of", "100", "d"}, "b\nc\nd\ne\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			first := r.write("d/b", "one")
			r.write("d/c", "two")
			third := r.write("d/d", "three")
			r.write("d/e", "four")
			requests := 0
			r.drive = exportListing{Drive: pages{r.drive}, list: func(opt api.ListOptions, p *api.EntryPage) error {
				requests++
				if requests != 1 {
					return nil
				}
				if p.Cursor == "" || len(p.Entries) != 2 || p.Entries[1].Path != "d/c" {
					t.Fatalf("unexpected first page: %+v", p)
				}
				// One atomic rename moves a seen entry past the cursor and
				// an unseen entry behind it. The number of rows stays the same.
				_, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
					{Kind: api.OpMove, ID: first.ID, Base: first.Rev, To: "d/z"},
					{Kind: api.OpMove, ID: third.ID, Base: third.Rev, To: "d/a"},
				}})
				return err
			}}
			r.expect(0, tc.want, "", tc.args...)
			if requests != 2 {
				t.Fatalf("got %d listing requests, want two", requests)
			}
		})
	}
}

func TestListingSnapshotContinuity(t *testing.T) {
	for _, mode := range []string{"legacy", "new epoch", "rewind", "missing snapshot"} {
		t.Run(mode, func(t *testing.T) {
			r := newRig(t)
			for _, p := range []string{"a", "b", "c"} {
				r.write(p, p)
			}
			r.drive = exportListing{Drive: pages{r.drive}, list: func(opt api.ListOptions, p *api.EntryPage) error {
				if mode == "legacy" {
					p.Snapshot = nil
				} else if opt.Cursor != "" {
					switch mode {
					case "new epoch":
						p.Snapshot.Epoch = "restored"
					case "rewind":
						p.Snapshot.Seq--
					case "missing snapshot":
						p.Snapshot = nil
					}
				}
				return nil
			}}
			if mode == "legacy" {
				r.expect(0, "a\nb\nc\n", "", "ls")
			} else {
				r.expect(ExitConflict, "a\nb\n", "drive changed", "ls")
			}
		})
	}
}

func TestDeletedAndAsOf(t *testing.T) {
	r := newRig(t)
	r.write("d/a", "a")
	r.expect(0, "", "Deleted d/a.", "rm", "d/a")
	r.expect(0, "", "", "ls", "d")
	r.expect(0, "d/a\n", "", "ls", "--deleted", "d")
	as := []string{"ls", "--as-of", "1"}
	r.expect(0, "a\n", "", append(as, "d")...)
	r.expect(0, "d/a\n", "", append(as, "d/a")...)
	r.expect(3, "", "nothing there", append(as, "d/zz")...)
}

func TestLongStatAndJSON(t *testing.T) {
	r := newRig(t)
	e := r.write("a.md", "hello")
	_, out, _ := r.cli("", "ls", "-l", "a.md")
	for _, want := range []string{"         5  ", "Ann (laptop)", " 1  a.md\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("ls -l: %q lacks %q", out, want)
		}
	}
	_, out, _ = r.cli("", "stat", "a.md")
	for _, want := range []string{"path:     a.md\n", "kind:     file\n", "rev:      1\n", "size:     5\n", "cid:      " + e.CID, "by:       Ann (laptop)\n", "exec:     false\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("stat: %q lacks %q", out, want)
		}
	}
	for _, args := range [][]string{{"ls", "--json"}, {"stat", "--json", "a.md"}, {"find", "--json", "*"}} {
		_, out, _ = r.cli("", args...)
		var got api.Entry
		if err := json.Unmarshal([]byte(out), &got); err != nil || got.CID != e.CID || strings.Count(out, "\n") != 1 {
			t.Errorf("%q: %q, %v", args, out, err)
		}
	}
	r.expect(0, `{"path":"a.md","id":"`+e.ID+`","rev":1,"size":5,"content":"ell"}`+"\n", "", "cat", "--json", "--bytes", "1-3", "a.md")
	_, out, _ = r.cli("", "grep", "--json", "ell")
	var match api.Match
	if err := json.Unmarshal([]byte(out), &match); err != nil || match.Line != 1 || match.Path != "a.md" {
		t.Errorf("grep --json: %q, %v", out, err)
	}
	r.write("b\u200f.md", "x")
	_, out, _ = r.cli("", "ls", "--json")
	if strings.ContainsRune(out, '\u200f') || !strings.Contains(out, `b\u200f.md`) {
		t.Errorf("unsafe name in JSON: %q", out)
	}
	r.expect(0, "a.md\nb\ufffd.md\n", "", "ls")
	for _, name := range []string{"ls", "cat", "grep", "find", "put", "edit", "mv", "rm", "mkdir", "stat"} {
		status, out, errOut := r.cli("", name, "x", "--help")
		if status != 0 || errOut != "" || !strings.Contains(out, "  bonito "+name+" ") && !strings.Contains(out, "| bonito "+name) || !strings.Contains(out, "--drive NAME") {
			t.Errorf("%s --help: %d %q %q", name, status, out, errOut)
		}
	}
}

// reads records how much of each block is asked for.
type reads struct {
	api.Drive
	asked *[]int64
}

func (d reads) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	*d.asked = append(*d.asked, length)
	return d.Drive.ReadBlock(ctx, hash, offset, length)
}

func TestCatReadsOnlyWhatIsAsked(t *testing.T) {
	r := newRig(t)
	line := strings.Repeat("a", 1023) + "\n"
	r.write("big", strings.Repeat(line, 3*api.BlockSize/1024))
	var asked []int64
	r.drive = reads{r.drive, &asked}
	for _, c := range []struct {
		flag, value string
		out         int
		asked       []int64
	}{
		{"--bytes", "10-19", 10, []int64{10}},
		{"--lines", "1:1", 1024, []int64{api.BlockSize}},
		{"--lines", "4096:4097", 2048, []int64{api.BlockSize, api.BlockSize}},
	} {
		asked = nil
		status, out, errOut := r.cli("", "cat", c.flag, c.value, "big")
		if status != 0 || len(out) != c.out || !slices.Equal(asked, c.asked) {
			t.Errorf("%s %s: %d, %d bytes, asked %v, %s", c.flag, c.value, status, len(out), asked, errOut)
		}
	}
}

func TestTerminal(t *testing.T) {
	r := newRig(t)
	r.write("bin", "a\x00b")
	r.write("latin", "caf\xe9 au lait")
	r.write("t.txt", "k\t\x1b[31mred\u202e\n")
	r.write("accent", "xé")
	old := isOutTerminal
	t.Cleanup(func() { isOutTerminal = old })

	r.expect(0, "a\x00b", "", "cat", "bin")
	r.expect(0, "t.txt:1:k\t\x1b[31mred\u202e\n", "2 files", "grep", "red")

	isOutTerminal = func(io.Writer) bool { return true }
	r.expect(1, "", "bin is not text", "cat", "bin")
	r.expect(1, "", "latin is not text", "cat", "latin")
	r.expect(0, "x\ufffd", "", "cat", "--bytes", "0-1", "accent")
	r.expect(0, "xé", "", "cat", "accent")
	r.expect(0, "t.txt:1:k\t\ufffd[31mred\ufffd\n", "2 files", "grep", "red")
}

func TestPut(t *testing.T) {
	r := newRig(t)
	dir := t.TempDir()
	local := func(name, text string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b := local("a.txt", "alpha", 0o755), local("b.txt", "beta", 0o644)

	// Windows needs --exec on the first put and keeps the mark on the next one.
	const hasExecBits = runtime.GOOS != "windows"
	if hasExecBits {
		r.expect(0, "a.txt rev 1\n", "", "put", a)
	} else {
		r.expect(0, "a.txt rev 1\n", "", "put", "--exec", a)
	}
	e, _ := r.seed.Stat(t.Context(), "a.txt")
	info, _ := os.Stat(a)
	if !e.Exec || !e.ModTime.Equal(info.ModTime()) || e.Actor.Session != "s-1" {
		t.Errorf("exec %v, time %v, session %q", e.Exec, e.ModTime, e.Actor.Session)
	}
	r.expect(0, "a.txt rev 1\n", "", "put", a)
	r.expect(0, "docs/a.txt rev 2\n", "", "put", a, "docs/")
	if e, err := r.seed.Stat(t.Context(), "docs/a.txt"); err != nil || e.Exec != hasExecBits {
		t.Errorf("plain put: exec %v, want %v, err %v", e.Exec, hasExecBits, err)
	}
	r.expect(0, "docs/b.txt rev 3\n", "", "put", b, "docs")
	r.expect(0, "c/a.txt rev 4\nc/b.txt rev 4\n", "", "put", a, b, "c/", "-m", "both")
	r.expect(2, "", "must be a folder", "put", a, b, "a.txt")
	r.expect(4, "", "docs/b.txt is already there at rev 3. Use --base 3", "put", a, "docs/b.txt")
	r.expect(0, "docs/b.txt rev 5\n", "", "put", "--replace", a, "docs/b.txt")
	r.expect(4, "", "changed since you read it", "put", "--base", "3", b, "docs/b.txt")
	r.expect(0, "docs/b.txt rev 6\n", "", "put", "--base", "5", b, "docs/b.txt")
	_, out, _ := r.cli("", "put", "--base", "5", "--on-conflict", "copy", local("z", "zzz", 0o644), "docs/b.txt")
	if !strings.HasPrefix(out, "docs/b.txt rev 6 kept as docs/b (conflict Bo ") {
		t.Errorf("copy: %q", out)
	}

	status, out, _ := r.cli("from stdin", "put", "-", "in.txt")
	if status != 0 || out != "in.txt rev 8\n" || r.read("in.txt") != "from stdin" {
		t.Errorf("stdin: %d %q", status, out)
	}
	if status, _, _ := r.cli("other", "put", "-", "in.txt"); status != 4 || r.read("in.txt") != "from stdin" {
		t.Errorf("stdin over a file: %d", status)
	}
	if status, _, _ := r.cli("x", "put", "-", "docs"); status != 2 {
		t.Errorf("stdin into a folder: %d", status)
	}

	r.write("m.txt", "1\n2\n3\n4\n5\n")
	base, _ := r.seed.Stat(t.Context(), "m.txt")
	r.write("m.txt", "one\n2\n3\n4\n5\n")
	_, out, _ = r.cli("1\n2\n3\n4\nfive\n", "put", "--base", "9", "--on-conflict", "merge", "-", "m.txt")
	if base.Rev != 9 || out != "m.txt rev 11 merged\n" || r.read("m.txt") != "one\n2\n3\n4\nfive\n" {
		t.Errorf("merge: base %d, %q, %q", base.Rev, out, r.read("m.txt"))
	}

	r.readOnly()
	r.expect(5, "", "read only", "put", a, "new.txt")
}

func TestPutFolder(t *testing.T) {
	r := newRig(t)
	root := filepath.Join(t.TempDir(), "proj")
	for name, text := range map[string]string{"x.txt": "x", "sub/y.txt": "y", ".env": "secret", ".git/config": "c", "node_modules/m/i.js": "j"} {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	skipped := "Skipped 3 local-only"
	if err := os.Symlink("x.txt", filepath.Join(root, "link")); err == nil {
		skipped = "Skipped 4 local-only"
	}
	r.expect(2, "", "Use -r", "put", root)
	r.expect(0, "proj/sub/y.txt rev 1\nproj/x.txt rev 1\n", skipped, "put", "-r", root)
	r.expect(0, "copy/sub/y.txt rev 2\ncopy/x.txt rev 2\n", skipped, "put", "-r", root, "copy")

	// One changed file stops the whole batch.
	r.write("proj/x.txt", "changed")
	if err := os.WriteFile(filepath.Join(root, "new.txt"), []byte("n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.expect(4, "", "proj/x.txt is already there at rev 3", "put", "-r", root)
	r.expect(3, "", "nothing there", "stat", "proj/new.txt")
	r.expect(0, "proj/new.txt rev 4\nproj/sub/y.txt rev 1\nproj/x.txt rev 4\n", skipped, "put", "-r", "--replace", root)
}

// commits records the size of every commit.
type commits struct {
	api.Drive
	sizes *[][2]int
}

func (d commits) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	inline := 0
	for _, op := range req.Ops {
		inline += len(op.Content.Inline)
	}
	*d.sizes = append(*d.sizes, [2]int{len(req.Ops), inline})
	return d.Drive.Commit(ctx, req)
}

func TestPutSplitsCommits(t *testing.T) {
	r := newRig(t)
	for _, c := range []struct {
		files, size int
		want        [][2]int
	}{
		{501, 1, [][2]int{{500, 500}, {1, 1}}},
		{129, api.MaxInline, [][2]int{{128, 8 << 20}, {1, api.MaxInline}}},
	} {
		dir := t.TempDir()
		for i := range c.files {
			if err := os.WriteFile(filepath.Join(dir, strings.Repeat("f", i%200+1)+string(rune('a'+i/200))), bytes.Repeat([]byte("."), c.size), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		var sizes [][2]int
		r.drive = commits{r.mem.Open(apitest.Grant{}), &sizes}
		status, _, errOut := r.cli("", "put", "-r", dir, "up"+strings.Repeat("x", c.size%7))
		if status != 0 || !slices.Equal(sizes, c.want) {
			t.Errorf("%d files: %d %v %s", c.files, status, sizes, errOut)
		}
	}
}

// A conflict found among a later commit's files must stop the earlier ones too.
func TestPutRefusesBeforeSending(t *testing.T) {
	r := newRig(t)
	dir := filepath.Join(t.TempDir(), "d")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.write("up/d/zz", "theirs")
	for i := range maxFilesPerCommit + 1 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%03d", i)), []byte("."), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "zz"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.expect(4, "", "up/d/zz is already there", "put", "-r", dir, "up/")
	r.expect(3, "", "nothing there", "stat", "up/d/f000")
}

func TestEdit(t *testing.T) {
	r := newRig(t)
	r.write("a.txt", "red green red\n")
	r.write("w.txt", "one\r\ntwo\r\n")

	r.expect(0, "a.txt rev 3\n", "", "edit", "a.txt", "--old", "green", "--new", "blue")
	r.expect(1, "", "a.txt: The old text occurs 2 times (lines 1, 1)", "edit", "a.txt", "--old", "red", "--new", "r")
	r.expect(1, "", "a.txt: The old text was not found.", "edit", "a.txt", "--old", "pink", "--new", "r")
	r.expect(2, "", "--new or --new-file", "edit", "a.txt", "--old", "red")
	r.expect(3, "", "no.txt:", "edit", "no.txt", "--old", "a", "--new", "b")
	r.expect(0, "a.txt rev 4\n", "", "edit", "--all", "--old=red", "--new=tan", "a.txt")
	r.expect(0, "w.txt rev 5\n", "", "edit", "w.txt", "--old", "one\ntwo", "--new", "1\n2")
	file := filepath.Join(t.TempDir(), "old")
	if err := os.WriteFile(file, []byte("blue"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.expect(0, "a.txt rev 6\n", "", "edit", "a.txt", "--old-file", file, "--new", "sky")
	if got := r.read("a.txt") + r.read("w.txt"); got != "tan sky tan\n1\r\n2\r\n" {
		t.Errorf("after edits: %q", got)
	}

	// One commit, and nothing changes if any edit fails.
	batch := `[{"path":"a.txt","old":"sky","new":"sea"},{"path":"w.txt","old":"1","new":"I"},{"path":"/a.txt","old":"sea","new":"ice"}]`
	status, out, errOut := r.cli(batch, "edit", "--json-edits", "-")
	if status != 0 || out != "a.txt rev 7\nw.txt rev 7\n" || r.read("a.txt") != "tan ice tan\n" {
		t.Errorf("batch: %d %q %q", status, out, errOut)
	}
	status, _, errOut = r.cli(`[{"path":"w.txt","old":"I","new":"J"},{"path":"a.txt","old":"nope","new":"x"}]`, "edit", "--json-edits", "-")
	if status != 1 || !strings.Contains(errOut, "a.txt: The old text") || r.read("w.txt") != "I\r\n2\r\n" {
		t.Errorf("failed batch: %d %q", status, errOut)
	}
	for _, bad := range []string{`{`, `[]`, `[{"path":"a.txt","old":"a","new":"b","al":true}]`, `[] []`, `[{"path":"a.txt","old":"a"}]`} {
		if status, _, _ := r.cli(bad, "edit", "--json-edits", "-"); status != 2 {
			t.Errorf("%s: %d", bad, status)
		}
	}
	r.readOnly()
	r.expect(5, "", "read only", "edit", "a.txt", "--old", "ice", "--new", "x")
}

// racer lets someone else commit between the read and the commit.
type racer struct {
	api.Drive
	times int
	other func()
}

func (d *racer) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if d.times > 0 {
		d.times--
		d.other()
	}
	return d.Drive.Commit(ctx, req)
}

func TestEditRace(t *testing.T) {
	was := editPatience
	editPatience = 2 * time.Second
	t.Cleanup(func() { editPatience = was })
	for _, c := range []struct {
		times, status int
		want          string
	}{
		{1, 0, "key = 1\n"},
		{12, 0, "key = 111111111111\n"},
		{1000, 4, ""},
	} {
		r := newRig(t)
		r.write("a", "value = \n")
		n := 0
		r.drive = &racer{r.drive, c.times, func() {
			n++
			r.write("a", "value = "+strings.Repeat("1", n)+"\n")
		}}
		status, _, errOut := r.cli("", "edit", "a", "--old", "value", "--new", "key")
		if c.want == "" {
			c.want = "value = " + strings.Repeat("1", n) + "\n"
		}
		if status != c.status || r.read("a") != c.want {
			t.Errorf("%d races: %d %q %q", c.times, status, r.read("a"), errOut)
		}
	}
}

// A change elsewhere in the file is merged by the server, without a retry.
func TestEditMerges(t *testing.T) {
	r := newRig(t)
	r.write("a.txt", "value\n2\n3\n4\n5\n")
	r.drive = &racer{r.drive, 1, func() { r.write("a.txt", "value\n2\n3\n4\nfive\n") }}
	r.expect(0, "a.txt rev 3 merged\n", "", "edit", "a.txt", "--old", "value", "--new", "key")
	if got := r.read("a.txt"); got != "key\n2\n3\n4\nfive\n" {
		t.Errorf("%q", got)
	}
}

func TestMoveRemoveMkdir(t *testing.T) {
	r := newRig(t)
	r.write("a", "a")
	r.write("b", "b")
	r.write("d/c", "c")

	r.expect(0, "a -> a2\n", "", "mv", "a", "a2")
	r.expect(0, "a2 -> d/a2\nb -> d/b\n", "", "mv", "a2", "b", "d")
	r.expect(0, "d/b -> new/b\n", "", "mv", "d/b", "new/")
	r.expect(4, "", "already there", "mv", "new/b", "d/c")
	r.expect(2, "", "must be a folder", "mv", "d/a2", "d/c", "nowhere")
	r.expect(3, "", "zz:", "mv", "zz", "y")

	r.expect(2, "", "d is a folder. Use -r", "rm", "d")
	r.expect(3, "", "zz:", "rm", "new/b", "zz")
	r.expect(0, "", "Deleted 2 items with 3 files in all. bonito trash lists what was deleted", "rm", "-r", "d", "new/b")
	r.expect(3, "", "nothing there", "stat", "d")

	r.expect(0, "p/q rev 8\nr rev 8\n", "", "mkdir", "p/q/", "r")
	r.expect(2, "", "give a folder", "mkdir", "/")

	// A change inside the folder after the delete started stops it.
	r.drive = &racer{r.drive, 1, func() { r.write("p/q/late", "l") }}
	r.expect(4, "", "changed since you read it", "rm", "-r", "p")

	r.readOnly()
	for _, args := range [][]string{{"rm", "-r", "r"}, {"mv", "r", "s"}, {"mkdir", "t"}} {
		r.expect(5, "", "read only", args...)
	}
}

func TestTerminalGetsNoControls(t *testing.T) {
	r := newRig(t)
	long := strings.Repeat("x", api.BlockSize-1)
	r.write("t.txt", "a\x1b]0;title\x07b\rc\u202ed\u009b\r\n\te\n")
	// A character and a line break that two blocks share.
	r.write("cut.txt", long+"é\r\n")
	r.write("crlf.txt", long+"\r\n\r")
	old := isOutTerminal
	t.Cleanup(func() { isOutTerminal = old })
	isOutTerminal = func(io.Writer) bool { return true }

	shown := "a\ufffd]0;title\ufffdb\ufffdc\ufffdd\ufffd\r\n\te\n"
	r.expect(0, shown, "", "cat", "t.txt")
	r.expect(0, shown, "", "cat", "--lines", "1:2", "t.txt")
	r.expect(0, long+"é\r\n", "", "cat", "cut.txt")
	r.expect(0, long+"\r\n\ufffd", "", "cat", "crlf.txt")
	r.expect(0, "a\x1b]0;title\x07b\rc\u202ed\u009b\r\n\te\n", "", "cat", "--raw", "t.txt")
	r.expect(0, "t.txt:2:\te\n", "", "grep", "e$", "t.txt")
	r.write("g.txt", "k\x1b[2J\n")
	r.expect(0, "g.txt:1:k\ufffd[2J\n", "", "grep", "k", "g.txt")
	r.expect(0, "g.txt:1:k\x1b[2J\n", "", "grep", "--raw", "k", "g.txt")
	isOutTerminal = func(io.Writer) bool { return false }
	r.expect(0, "k\x1b[2J\n", "", "cat", "g.txt")
}

func TestTimesAreLocal(t *testing.T) {
	r := newRig(t)
	e := r.write("a.md", "x")
	old := time.Local
	t.Cleanup(func() { time.Local = old })
	time.Local = time.FixedZone("far", 13*3600+45*60)
	want := e.ModTime.In(time.Local).Format("2006-01-02 15:04")
	for _, args := range [][]string{{"ls", "-l"}, {"stat", "a.md"}} {
		if status, out, _ := r.cli("", args...); status != 0 || !strings.Contains(out, want) {
			t.Errorf("%v: no %s in %q", args, want, out)
		}
	}
	status, out, _ := r.cli("", "stat", "--json", "a.md")
	var got api.Entry
	if err := json.Unmarshal([]byte(out), &got); status != 0 || err != nil || !strings.Contains(out, e.ModTime.UTC().Format("2006-01-02T15:04")) {
		t.Errorf("--json is not UTC: %v %q", err, out)
	}
}

func TestOtherCaseIsNamed(t *testing.T) {
	r := newRig(t)
	r.write("docs/Plan.md", "x")
	local := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(local, []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	const folder, file = "There is no Docs. There is docs.", "There is no docs/plan.md. There is docs/Plan.md."
	for _, c := range []struct {
		want string
		args []string
	}{
		{folder, []string{"stat", "Docs"}},
		{folder, []string{"ls", "Docs"}},
		{folder, []string{"find", "*", "Docs"}},
		{folder, []string{"cat", "Docs/Plan.md"}},
		{folder, []string{"grep", "x", "Docs"}},
		{folder, []string{"rm", "Docs/Plan.md"}},
		{folder, []string{"mv", "Docs", "other"}},
		{folder, []string{"put", local, "Docs/new.md"}},
		{folder, []string{"put", local, "Docs/"}},
		{folder, []string{"put", "-r", local, "Docs/"}},
		{file, []string{"put", "--replace", local, "docs/plan.md"}},
		{file, []string{"cat", "docs/plan.md"}},
	} {
		if status, out, errOut := r.cli("", c.args...); status != ExitNotFound || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: status %d, %q %q", c.args, status, out, errOut)
		}
	}
	r.expect(3, "", "nope: There is nothing there.", "stat", "nope")
	if got := r.read("docs/Plan.md"); got != "x" {
		t.Errorf("it was changed: %q", got)
	}
}

func TestRemoveSaysHowToUndo(t *testing.T) {
	r := newRig(t)
	r.write("a b.md", "x")
	_, _, hint := r.cli("", "rm", "a b.md")
	for _, want := range []string{"bonito trash lists", "bonito restore PATH brings"} {
		if !strings.Contains(hint, want) {
			t.Fatalf("hint: %q", hint)
		}
	}
	if status, out, errOut := r.cli("", "trash"); status != 0 || !strings.Contains(out, "a b.md") {
		t.Fatalf("trash: %d %q %q", status, out, errOut)
	}
	if status, out, errOut := r.cli("", "restore", "a b.md"); status != 0 || r.read("a b.md") != "x" {
		t.Fatalf("restore: %d %q %q", status, out, errOut)
	}
}

func TestConflictCopySaysWhy(t *testing.T) {
	r := newRig(t)
	r.write("a.md", "one")
	r.write("b.md", "later")
	status, out, errOut := r.cli("two", "put", "--base", "2", "--on-conflict", "copy", "-", "a.md")
	if status != 0 || !strings.Contains(out, "kept as a (conflict") || !strings.Contains(out, "had changed, so both are kept.") {
		t.Errorf("%d %q %q", status, out, errOut)
	}
}

func TestFileFlagDiagnostics(t *testing.T) {
	r := newRig(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"ls", "--json=2"}, `invalid boolean value "2" for -json. Use true or false.`},
		{[]string{"ls", "-l=no"}, `invalid boolean value "no" for -l. Use true or false.`},
		{[]string{"ls", "--deleted=maybe"}, `invalid boolean value "maybe" for -deleted. Use true or false.`},
		{[]string{"grep", "word", "-i=bad"}, `invalid boolean value "bad" for -i. Use true or false.`},
		{[]string{"ls", "--json=a: parse error"}, `"a: parse error" for -json. Use true or false.`},
		{[]string{"ls", "--as-of", "a: parse error"}, `"a: parse error" for flag -as-of, which needs a number.`},
		{[]string{"ls", "--as-of=x", "--json=2"}, `"x" for flag -as-of, which needs a number.`},
		{[]string{"ls", "--json=false", "a", "b"}, "give one path."},
	} {
		r.expect(2, "", tc.want, tc.args...)
	}
}

func TestWordsForMistakes(t *testing.T) {
	r := newRig(t)
	r.write("a.md", "(x\n")
	r.expect(0, "path:     /\nkind:     folder\n", "", "stat", "/")
	if _, out, _ := r.cli("", "stat", "a.md"); strings.Contains(out, "session:") && strings.Contains(out, "session:  \n") || strings.Contains(out, "copy of:") {
		t.Errorf("an empty field: %q", out)
	}
	r.expect(3, "", "a.md has no rev 99.", "cat", "--rev", "99", "a.md")
	r.expect(1, "", "There is no file no.txt on this computer.", "put", "no.txt")
	r.expect(2, "", "for flag -as-of, which needs a number.", "ls", "--as-of", "x")
	r.expect(1, "", "add -F.", "grep", "(")
}
