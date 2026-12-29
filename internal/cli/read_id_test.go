package cli

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/history"
	"github.com/bonito-labs/drive/internal/merge"
)

func TestReadFileID(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		// Both files have versions 1 and 2, even after their folders move.
		t.Chdir(t.TempDir())
		const path = "cur/x.txt"
		r.ops(previewPut(path, "one\r\nold"), previewPut("b/x.txt", "red\n"))
		a, b := previewPut(path, "one\r\nnew\n"), previewPut("b/x.txt", "blue\n")
		a.Base, b.Base = 1, 1
		r.ops(a, b)
		status, out, msg := r.cli("", "get", "--json", path, "saved")
		var saved api.Entry
		if status != 0 || msg != "" || json.Unmarshal([]byte(out), &saved) != nil || saved.ID == "" || saved.Rev != 2 {
			t.Fatalf("get: %d %q %q", status, out, msg)
		}
		r.swap()
		r.expect(0, "red\n", "", "cat", "--rev", "1", path)
		r.expect(0, "one\r\nnew\n", "", "cat", "--file-id", saved.ID)
		r.expect(0, "old", "", "cat", "--file-id", saved.ID, "--rev", "1", "--lines", "2:")
		r.expect(0, `{"path":"old/x.txt","id":"`+saved.ID+`","rev":1,"size":8,"content":"one"}`+"\n", "",
			"cat", "--json", "--file-id", saved.ID, "--rev", "1", "--bytes", "0-2")
		r.expect(0, `{"path":"old/x.txt","id":"`+saved.ID+`","rev":1,"size":8,"local":"before"}`+"\n", "",
			"get", "--json", "--file-id", saved.ID, "--rev", "1", "before")
		r.expect(ExitConflict, "", "already there", "get", "--file-id", saved.ID, "before")

		r.says(0, "", "cur/x.txt: 1 line added, 1 line removed.\n"+
			"--- cur/x.txt\trev 1, Ann (laptop), TIME\n+++ cur/x.txt\trev 2, Ann (laptop), TIME\n"+
			"@@ -1,1 +1,1 @@\n-red\n+blue\n", "diff", path, "1", "2")
		const want = "old/x.txt: 1 line added, 1 line removed.\n" +
			"--- old/x.txt\trev 1, Ann (laptop), TIME\n+++ old/x.txt\trev 2, Ann (laptop), TIME\n" +
			"@@ -1,2 +1,2 @@\n one\r\n-old\n\\ No newline at end of file\n+new\n"
		r.says(0, "", want, "diff", "--file-id", saved.ID)
		r.expect(0, "old/x.txt: Nothing in it changed.\n", "", "diff", "--file-id", saved.ID, "2", "--file-id", saved.ID)
		r.write("old/x.txt", "later\n")
		r.says(0, "", want, "diff", "--file-id", saved.ID, "1", "2")

		r.rename("old/x.txt", "archived")
		r.remove("archived")
		r.write("archived", "replacement\n")
		r.expect(ExitNotFound, "", saved.ID, "cat", "--file-id", saved.ID)
		r.expect(ExitNotFound, "", saved.ID, "get", "--file-id", saved.ID)
		r.expect(0, "old", "", "cat", "--file-id", saved.ID, "--rev", "1", "--bytes", "-3")
		r.expect(0, "archived rev 2\n", "", "get", "--file-id", saved.ID, "--rev", "2")
		getFiles(t, map[string]string{"before": "one\r\nold", "saved": "one\r\nnew\n", "archived": "one\r\nnew\n"})
		status, out, msg = r.cli("", "diff", "--file-id", saved.ID, "1", "2", "--json")
		var f history.FileDiff
		lines := []history.Line{{Op: " ", Text: "one\r"}, {Op: "-", Text: "old", Open: true}, {Op: "+", Text: "new"}}
		if status != 0 || msg != "" || json.Unmarshal([]byte(out), &f) != nil ||
			f.ID != saved.ID || f.Path != "archived" || f.From == nil || f.To == nil ||
			f.From.ID != saved.ID || f.From.Rev != 1 || f.To.ID != saved.ID || f.To.Rev != 2 ||
			len(f.Hunks) != 1 || !slices.Equal(f.Hunks[0].Lines, lines) {
			t.Fatalf("diff: %d %q %q", status, out, msg)
		}
		r.expect(ExitNotFound, "", saved.ID, "diff", "--file-id", saved.ID, "1")
		r.expect(ExitNotFound, "", "no version 8", "diff", "--file-id", saved.ID, "1", "8")
	})
}

func TestDiffFileIDLimits(t *testing.T) {
	r := newRig(t)
	id := r.write("data", "\x00a").ID
	r.write("data", "\x00b")
	r.write("data", "text\n")
	r.write("data", strings.Repeat("x", merge.MaxSize+1))
	r.readOnly()
	r.expect(0, "data: rev 1 -> rev 2  Changed, still 2 bytes.\n", "", "diff", "--file-id", id, "1", "2")
	var asked []int64
	r.drive = reads{r.drive, &asked}
	status, out, msg := r.cli("", "diff", "--json", "--file-id", id, "3", "4")
	var f history.FileDiff
	if status != 0 || msg != "" || json.Unmarshal([]byte(out), &f) != nil ||
		f.Kind != history.BinaryDiff || len(f.Hunks) != 0 || len(asked) != 0 {
		t.Fatalf("large diff: %d %.500q %q, reads %v", status, out, msg, asked)
	}
}

func TestHistoryFileID(t *testing.T) {
	r := newRig(t)
	log := r.write("in/log.csv", "worker,status\n")
	r.says(0, "A,done\n", "in/log.csv rev 2\n", "append", log.Path, "-m", "batch A")
	r.expect(0, "in/log.csv -> out/old.csv\n", "", "mv", log.Path, "out/old.csv")
	r.write(log.Path, "replacement\n")
	r.expect(0, "", "Deleted out/old.csv.", "rm", "out/old.csv")

	r.readOnly()
	calls := 0
	r.drive = countedHistory{r.drive, 1, &calls}
	status, out, msg := r.cli("", "history", "--file-id", log.ID, "--json", "-n", "3")
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if status != 0 || msg != "" || len(lines) != 3 || calls != 4 {
		t.Fatalf("history: %d, %q, %q, %d calls", status, out, msg, calls)
	}
	for i, want := range []struct{ rev, prev int64 }{{5, 3}, {3, 2}, {2, 1}} {
		var c api.Change
		if err := json.Unmarshal([]byte(lines[i]), &c); err != nil || c.Entry.ID != log.ID ||
			c.Seq != want.rev || c.Entry.Rev != want.rev || c.PrevRev != want.prev {
			t.Fatalf("change %d: %s, %v", i, lines[i], err)
		}
	}

	r.says(0, "", "4  TIME  Ann (laptop)\n    new       in/log.csv\n", "history", log.Path)
	r.says(0, "", "1  TIME  Ann (laptop)\n    new       in/log.csv\n", "history", "--file-id", log.ID, "--by", "laptop", "--since", "1h")
	r.expect(ExitFailed, "", "Nothing changed there.", "history", "--file-id", log.ID, "--session", "other")

	r.drive = r.mem.Open(apitest.Grant{Prefix: "in", ReadOnly: true})
	r.says(0, "", `3  TIME  Bo  session s-1
    deleted   in/log.csv
2  TIME  Bo  batch A  session s-1
    edited    in/log.csv
`, "history", "--file-id", log.ID, "--session", "s-1")
}

func TestReadFileIDUsage(t *testing.T) {
	r := newRig(t)
	t.Chdir(t.TempDir())
	id := r.write("plan", "by id").ID
	r.write(id, "by path")
	r.expect(0, "by path", "", "cat", id)
	r.expect(0, "by id", "", "cat", "--file-id", id, "--file-id", id)
	for _, cmd := range []string{"cat", "get", "history", "diff"} {
		r.expect(ExitUsage, "", "nonempty id", cmd, "--file-id=")
		r.expect(ExitUsage, "", "nonempty id", cmd, "--file-id", " \t ")
		r.expect(ExitUsage, "", "nonempty id", cmd, "--file-id=a", "--file-id=b")
		// Explicit IDs must never fall back to an existing path.
		if cmd == "history" {
			r.expect(ExitFailed, "", "Nothing changed there.", cmd, "--file-id=plan", "--json")
		} else {
			r.expect(ExitNotFound, "", "file id plan", cmd, "--file-id=plan", "--json")
		}
	}
	for _, cmd := range []string{"cat", "get"} {
		r.expect(ExitUsage, "", "--rev needs", cmd, "--file-id", id, "--rev", "0")
		r.expect(ExitNotFound, "", "history --file-id", cmd, "--file-id", id, "--rev", "99")
	}
	r.expect(ExitUsage, "", "path", "cat", "--file-id=a", "plan")
	r.expect(ExitUsage, "", "at most one", "get", "--file-id=a", "plan", "out")
	r.expect(ExitUsage, "", "bonito cat", "get", "--file-id=a", "-")
	r.expect(ExitUsage, "", "without a path", "history", "plan", "--file-id=a")
	r.expect(ExitUsage, "", "--inputs", "history", "--file-id=a", "--inputs")
	r.expect(ExitUsage, "", "--stale", "history", "--file-id=a", "--stale")
	r.expect(ExitUsage, "", "--commit", "diff", "--file-id=a", "--commit", "1")
	r.expect(ExitUsage, "", "without a path", "diff", "plan", "--file-id=a")
	r.expect(ExitUsage, "", "two", "diff", "--file-id=a", "1", "2", "3")
	r.expect(ExitUsage, "", "version", "diff", "--file-id=a", "1", "0")
	getFiles(t, nil)
}

func TestReadFileIDTerminal(t *testing.T) {
	r := newRig(t)
	id := r.write("photo.bin", "\xff\x00").ID
	old := isOutTerminal
	t.Cleanup(func() { isOutTerminal = old })
	isOutTerminal = func(io.Writer) bool { return true }
	r.expect(ExitFailed, "", "bonito get --file-id ID", "cat", "--file-id", id)
	r.expect(0, "\xff\x00", "", "cat", "--raw", "--file-id", id)
}

// The original and its replacement can share revision numbers. A read
// must not accept a reply naming the replacement instead.
type latestFileReply struct {
	api.Drive
	id string
}

func (d latestFileReply) Manifest(ctx context.Context, _ string, _ int64) (api.Manifest, error) {
	return d.Drive.Manifest(ctx, d.id, 0)
}

func (d latestFileReply) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	opt.ID = d.id
	return d.Drive.History(ctx, opt)
}

func TestReadFileIDMismatch(t *testing.T) {
	r := fileIDRig{rig: newRig(t)}
	t.Chdir(t.TempDir())
	r.twoFolders()
	id := r.get("cur/x.txt", "saved")[3]
	r.swap()
	other := r.get("cur/x.txt", "replacement")[3]
	var asked []int64
	r.drive = latestFileReply{reads{r.drive, &asked}, other}
	for _, cmd := range []string{"cat", "get", "history", "diff"} {
		r.expect(ExitFailed, "", "different file", cmd, "--file-id", id, "--json")
	}
	r.expect(ExitFailed, "", "different file", "diff", "--file-id", id, "1", "1")
	// A reply can also have the correct ID but ignore the requested revision.
	r.write("old/x.txt", "changed")
	r.drive = latestFileReply{reads{r.seed, &asked}, id}
	for _, cmd := range []string{"cat", "get"} {
		r.expect(ExitFailed, "", "instead of rev 1", cmd, "--file-id", id, "--rev", "1")
	}
	r.expect(ExitFailed, "", "instead of rev 1", "diff", "--file-id", id, "1", "1")
	if len(asked) != 0 {
		t.Fatalf("read replacement blocks: %v", asked)
	}
	getFiles(t, map[string]string{"saved": fileIDRead, "replacement": fileIDOther})
}

func TestReadFileIDOutsideFolder(t *testing.T) {
	t.Chdir(t.TempDir())
	r := fileIDRig{rig: newRig(t)}
	e := r.write("team/plan", "first")
	r.write("team/plan", "second")
	r.drive = r.mem.Open(apitest.Grant{Prefix: "team", ReadOnly: true})
	r.expect(0, "first", "", "cat", "--file-id", e.ID, "--rev", "1")
	r.rename("team/plan", "private/hidden")
	r.write("team/plan", "replacement")
	for _, args := range [][]string{
		{"cat", "--file-id", e.ID, "--rev", "1"},
		{"get", "--file-id", e.ID, "--rev", "1", "saved"},
		{"diff", "--file-id", e.ID, "1", "2"},
	} {
		code, out, msg := r.cli("", args...)
		if code != ExitNotFound || out != "" || strings.Contains(msg, "private") || strings.Contains(msg, "hidden") {
			t.Fatalf("%q: status %d, stdout %q, stderr %q", args, code, out, msg)
		}
	}
	getFiles(t, nil)
}
