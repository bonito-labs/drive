package cli

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func TestCommandsRecordWhatAFileWasMadeFrom(t *testing.T) {
	d := newDesk(t)
	d.at("team", "in/a.csv", "1\n")
	d.at("team", "in/b.csv", "2\n")
	d.at("team", "in/c.csv", "3\n")
	d.vars["BONITO_SESSION"] = "s/1"
	d.reads("team", "in/a.csv", "1\n")
	d.ok("cat", "in/b.csv", "--lines", "1:1")
	d.at("team", "report.md", "3 in all\n")
	r := d.ok("history", "--inputs", "report.md")
	if !strings.Contains(r.out, "same      in/a.csv\n") || !strings.Contains(r.out, "same      in/b.csv\n") || strings.Contains(r.out, "c.csv") {
		t.Fatalf("%s", r.out)
	}
	d.exits(0, "No changes found in the recorded inputs checked", "history", "--stale")

	d.vars["BONITO_SESSION"] = "another"
	d.at("team", "in/a.csv", "10\n")
	d.at("team", "other.md", "nothing read\n")
	d.exits(0, "changed   in/a.csv", "history", "--stale")
	d.exits(0, "Nobody recorded", "history", "--inputs", "other.md")

	// The same goes for a draft, and for what is accepted from it.
	d.vars["BONITO_SESSION"] = "third"
	d.ok("draft", "new", "x")
	d.at("team/x", "in/c.csv", "30\n")
	d.reads("team/x", "in/b.csv", "2\n")
	d.at("team/x", "sum.md", "32\n")
	d.exits(0, "same      in/b.csv", "history", "--drive", "team/x", "--inputs", "sum.md")
	d.ok("draft", "accept", "x", "--yes")
	d.exits(0, "same      in/b.csv", "history", "--inputs", "sum.md")

	dir := filepath.Join(d.vars["BONITO_HOME"], "reads")
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 2 {
		t.Fatalf("%v %v", files, err)
	}
	long := time.Now().Add(-8 * 24 * time.Hour)
	for _, f := range files {
		if err := os.Chtimes(filepath.Join(dir, f.Name()), long, long); err != nil {
			t.Fatal(err)
		}
	}
	d.vars["BONITO_SESSION"] = "fourth"
	d.reads("team", "in/b.csv", "2\n")
	if files, _ = os.ReadDir(dir); len(files) != 1 {
		t.Fatalf("old reads are kept: %v", files)
	}
}

func TestMCPKeepsWhatASessionHasReadWhenItStartsAgain(t *testing.T) {
	d := newDesk(t)
	for _, name := range []string{"a", "b", "c"} {
		d.at("team", "in/"+name+".csv", name+"\n")
	}
	d.ok("connect", "claude", "--yes")
	d.ok("connect", "cursor", "--yes")
	d.vars["BONITO_SESSION"] = "s/1"
	inputs := func(path string, want ...string) {
		t.Helper()
		out := d.ok("history", "--inputs", path).out
		for _, name := range []string{"a", "b", "c"} {
			if has := strings.Contains(out, "same      in/"+name+".csv\n"); has != slices.Contains(want, name) {
				t.Fatalf("%s should have %v:\n%s", path, want, out)
			}
		}
		if len(want) == 0 && !strings.Contains(out, "Nobody recorded") {
			t.Fatalf("%s:\n%s", path, out)
		}
	}
	// Each call is a server of its own.
	d.ask("claude", "read", map[string]any{"path": "in/a.csv"})
	d.ask("claude", "grep", map[string]any{"pattern": "b", "path": "in/b.csv"})
	d.saved("claude", "one.md")
	inputs("one.md", "a", "b")
	if got := d.ask("claude", "write", map[string]any{"path": "in/a.csv", "content": "x"}); !strings.Contains(got, "exists") && !strings.Contains(got, "read") {
		t.Fatalf("a file was replaced on what an earlier server had shown: %s", got)
	}

	// Its shell is the same session, and another agent is not.
	d.vars["CLAUDECODE"] = "1"
	d.reads("team", "in/c.csv", "c\n")
	d.at("team", "shell.md", "x\n")
	delete(d.vars, "CLAUDECODE")
	inputs("shell.md", "a", "b", "c")
	d.saved("claude", "two.md")
	inputs("two.md", "a", "b", "c")
	d.saved("cursor", "other.md")
	inputs("other.md")
	d.at("team", "person.md", "x\n")
	inputs("person.md")

	d.vars["BONITO_SESSION"] = "s/2"
	d.saved("claude", "later.md")
	inputs("later.md")

	delete(d.vars, "BONITO_SESSION")
	d.ask("claude", "read", map[string]any{"path": "in/a.csv"})
	d.saved("claude", "unnamed.md")
	inputs("unnamed.md")

	d.exits(0, "No changes found in the recorded inputs checked", "stale")
	d.at("team", "unrelated.md", "x\n")
	d.exits(0, "No changes found in the recorded inputs checked", "stale")
	d.at("team", "in/a.csv", "10\n")
	d.exits(0, "one.md", "stale")
}

func TestAnOldVersionDoesNotReplaceTheNewestRead(t *testing.T) {
	d := newDesk(t)
	d.at("team", "in.md", "1\n")
	d.at("team", "in.md", "2\n")
	d.vars["BONITO_SESSION"] = "s"
	d.reads("team", "in.md", "2\n")
	d.ok("cat", "--rev", "1", "in.md")
	d.at("team", "out.md", "2\n")
	d.exits(0, "same      in.md", "history", "--inputs", "out.md")
}

func TestReadsStayOnTheirDriveAndDraft(t *testing.T) {
	d := newDesk(t)
	d.at("team", "in.md", "one\n")
	d.at("team", "same.md", "same\n")
	d.ok("draft", "new", "x")
	d.at("team/x", "in.md", "in the draft\n")
	d.at("team", "in.md", "on the drive\n")
	d.vars["BONITO_SESSION"] = "s"
	d.reads("team/x", "in.md", "in the draft\n")
	d.at("team", "out.md", "x\n")
	d.exits(0, "Nobody recorded", "history", "--inputs", "out.md")

	// What the drive had when the draft was made is the same in both.
	d.vars["BONITO_SESSION"] = "s2"
	d.reads("team", "same.md", "same\n")
	d.reads("team", "in.md", "on the drive\n")
	d.at("team", "same.md", "not the same\n")
	d.reads("team", "same.md", "not the same\n")
	d.at("team/x", "sum.md", "x\n")
	r := d.ok("history", "--drive", "team/x", "--inputs", "sum.md")
	if !strings.Contains(r.out, "same      same.md") || strings.Contains(r.out, "in.md") {
		t.Fatal(r.out)
	}
}

func TestReadsEndWithTheTokenOfAnAgent(t *testing.T) {
	d := newDesk(t)
	d.at("team", "in.md", "x\n")
	d.vars["BONITO_SESSION"] = "s"
	d.ok("connect", "claude", "--yes")
	d.ask("claude", "read", map[string]any{"path": "in.md"})
	d.ok("disconnect", "claude", "--yes")
	d.ok("connect", "claude", "--yes")
	d.saved("claude", "out.md")
	d.exits(0, "Nobody recorded", "history", "--inputs", "out.md")
}

func TestKeptReadsAreBoundedAndSurviveDamage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reads", "x")
	for i := range int64(2) {
		reads := make([]api.Read, 20_000)
		for j := range reads {
			reads[j] = api.Read{ID: fmt.Sprintf("file-%d", j), Rev: i + 1}
		}
		keepReads(path, reads...)
	}
	keepReads(path, api.Read{ID: "last", Rev: 7})
	got := keptReads(path, math.MaxInt64)
	if len(got) != api.MaxReads || got[len(got)-1] != (api.Read{ID: "last", Rev: 7}) || got[0].Rev != 2 {
		t.Fatalf("%d kept, %v to %v", len(got), got[0], got[len(got)-1])
	}
	if info, err := os.Stat(path); err != nil || info.Size() > maxReadsFile {
		t.Fatal(info.Size(), err)
	}
	if err := os.WriteFile(path, []byte("a 5\n\na\na 99junk\n b 3\nc 1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := keptReads(path, math.MaxInt64); !slices.Equal(got, []api.Read{{ID: "a", Rev: 5}, {ID: "c", Rev: 1}}) {
		t.Fatal(got)
	}
}
