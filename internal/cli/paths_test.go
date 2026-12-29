package cli

import (
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// twoDrives has the drive team beside Drive, the usual one.
func twoDrives(t *testing.T) *desk {
	d := newDesk(t)
	if _, err := d.owner.CreateDrive(t.Context(), "Drive"); err != nil {
		t.Fatal(err)
	}
	d.vars["BONITO_DRIVE"] = "Drive"
	return d
}

func TestDriveColonPath(t *testing.T) {
	d := twoDrives(t)
	root := folder(t, map[string]string{"a.txt": "one\n", "sub/b.txt": "two\n"})
	d.exits(0, "to team:s2 in", "import", root, "team/s2")
	d.reads("team", "s2/a.txt", "one\n")

	d.exits(0, "sub/", "ls", "team:s2")
	d.exits(0, "s2/", "ls", "team:")
	d.exits(0, "one", "cat", "team:s2/a.txt")
	d.exits(0, "s2/a.txt", "stat", "team:s2/a.txt")
	d.exits(0, "rev", "edit", "team:s2/a.txt", "--old", "one", "--new", "1")
	if r := bonito(d.vars, `[{"path":"team:s2/a.txt","old":"1","new":"uno"}]`, "edit", "--json-edits", "-"); r.status != 0 {
		t.Fatalf("%+v", r)
	}
	d.exits(0, "+uno", "diff", "team:s2/a.txt")
	d.exits(0, "s2/a.txt", "history", "team:s2/a.txt")
	d.exits(0, "s2/a.txt", "find", "a.*", "team:s2")
	d.exits(0, "s2/a.txt:1:uno", "grep", "uno", "team:s2")
	d.exits(0, "http", "link", "team:s2/a.txt")
	d.exits(0, "s2/c.txt", "mv", "team:s2/a.txt", "team:s2/c.txt")
	d.exits(0, "Deleted", "rm", "team:s2/c.txt")
	d.exits(0, "s2/c.txt", "trash", "team:s2")
	d.exits(0, "s2/c.txt", "restore", "team:s2/c.txt")
	d.exits(0, "made/deep", "mkdir", "team:made/deep")
	d.exits(0, "made/deep/c.txt", "put", filepath.Join(root, "a.txt"), "team:made/deep/c.txt")
	out := filepath.Join(t.TempDir(), "got")
	d.exits(0, "rev", "get", "team:made/deep/c.txt", out)
	d.exits(0, "Made the draft", "draft", "new", "d1", "team:s2")
	d.exits(0, "", "export", filepath.Join(t.TempDir(), "out"), "team:s2")
	if r := bonito(d.vars, "", "token", "create", "--label", "x", "--folder", "team:s2"); r.status != 0 || !strings.Contains(r.errOut, "team/s2") {
		t.Fatalf("%d %q", r.status, r.errOut)
	}

	// Import takes what it prints.
	d.exits(0, "to team:e in", "import", root, "team:e")
	d.reads("team", "e/a.txt", "one\n")
	d.exits(0, "to team:e in", "import", root, "team:e")

	d.exits(0, "Deleted", "rm", "-r", "team:s2")
}

func TestDriveColonPathNeverTheWrongDrive(t *testing.T) {
	d := twoDrives(t)
	d.at("team", "s2/a.txt", "theirs")
	d.at("Drive", "s2/a.txt", "mine")

	d.exits(ExitUsage, "different drives", "cat", "--drive", "Drive", "team:s2/a.txt")
	d.exits(0, "theirs", "cat", "--drive", "team", "team:s2/a.txt")
	d.exits(ExitUsage, "names the drive team, but s2/a.txt does not", "mv", "s2/a.txt", "team:b")
	d.exits(ExitUsage, "names the drive team, but b does not", "mv", "team:s2/a.txt", "b")
	d.exits(ExitUsage, "different drives", "rm", "team:s2/a.txt", "Drive:s2/a.txt")
	d.reads("Drive", "s2/a.txt", "mine")
	d.reads("team", "s2/a.txt", "theirs")

	// A colon that names no drive is part of a name.
	d.at("Drive", "notes/10:30", "time")
	d.reads("Drive", "notes/10:30", "time")
	d.exits(0, "time", "cat", "notes/10:30")

	// What really has such a name stays in reach.
	d.ok("put", "--drive", "Drive", filepath.Join(folder(t, map[string]string{"f": "literal"}), "f"), "./team:e")
	d.at("team", "e", "other")
	r := d.exits(ExitUsage, "can mean two things", "cat", "team:e")
	if !strings.Contains(r.errOut, "--drive Drive") || !strings.Contains(r.errOut, "--drive team e") {
		t.Fatalf("%+v", r)
	}
	d.exits(ExitUsage, "can mean two things", "rm", "team:e")
	d.reads("Drive", "team:e", "literal")
	d.reads("team", "e", "other")
	d.exits(0, "literal", "cat", "./team:e")
}

func TestDriveNamedAsAFolder(t *testing.T) {
	d := twoDrives(t)
	d.at("team", "s2/a.txt", "x")
	for _, args := range [][]string{{"rm", "-r", "team/s2"}, {"ls", "team/s2"}, {"cat", "team/s2/a.txt"}} {
		want := "Did you mean team:" + strings.TrimPrefix(args[len(args)-1], "team/") + "?"
		d.exits(ExitNotFound, want, args...)
	}
	r := d.exits(ExitNotFound, "", "cat", "s2/a.txt")
	if strings.Contains(r.errOut, "Did you mean") {
		t.Fatalf("%+v", r)
	}
}

func TestDriveColonPathInADraft(t *testing.T) {
	d := twoDrives(t)
	d.at("team", "docs/a.txt", "old\n")
	d.ok("draft", "new", "--drive", "team", "d1")
	d.at("team/d1", "docs/a.txt", "new\n")
	d.exits(ExitUsage, "different drives", "draft", "accept", "--yes", "team/d1", "Drive:docs/a.txt")
	d.exits(0, "Accepted 1", "draft", "accept", "--yes", "team/d1", "team:docs/a.txt")
	d.reads("team", "docs/a.txt", "new\n")

	// What an import into a draft prints opens the draft again.
	d.ok("draft", "new", "--drive", "team", "d2")
	root := folder(t, map[string]string{"z.txt": "z"})
	r := d.exits(0, "Imported", "import", root, "team/d2:in")
	spelled := regexp.MustCompile(`to (.+:in) in `).FindStringSubmatch(r.out)
	if spelled == nil {
		t.Fatalf("%+v", r)
	}
	d.exits(0, "z.txt", "ls", spelled[1])
}

func TestRmSaysWhatWent(t *testing.T) {
	d := twoDrives(t)
	for _, p := range []string{"big/a", "big/sub/b", "big/sub/c", "one", "two"} {
		d.at("team", p, "x")
	}
	d.ok("mkdir", "team:hollow")
	info, err := d.drive.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	d.exits(0, "Deleted one. bonito trash --drive local/"+info.ID+" lists what was deleted, and bonito restore --drive local/"+info.ID+" PATH brings one back.", "rm", "team:one")
	d.exits(0, "Deleted the empty folder hollow.", "rm", "-r", "team:hollow")
	r := d.ok("rm", "-r", "--json", "--drive", "team", "big", "two")
	if !strings.Contains(r.out, `"files":3`) || !strings.Contains(r.errOut, "Deleted 2 items with 4 files in all.") {
		t.Fatalf("%+v", r)
	}
	d.ok("restore", "team:big")
	d.exits(0, "Deleted the folder big with 3 files.", "rm", "-r", "team:big")
	if got := deletedText([]api.OpResult{{Outcome: api.Applied, Entry: api.Entry{Path: "old", Kind: api.Folder}}}); got != "Deleted the folder old." {
		t.Fatal(got)
	}
}

func TestHistoryAndUndoHints(t *testing.T) {
	d := twoDrives(t)
	d.at("team", "one", "original")
	d.at("Drive", "one", "unrelated")
	d.ok("rm", "team:one")
	d.ok("rm", "Drive:one")
	old := isOutTerminal
	isOutTerminal = func(io.Writer) bool { return true }
	t.Cleanup(func() { isOutTerminal = old })
	info, err := d.drive.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	drive := " --drive local/" + info.ID
	d.at("team", "two", "second")
	d.exits(0, "bonito diff --commit N"+drive+", then preview it with bonito undo N"+drive+".", "undo", "--drive", "team", "--dry-run", "2", "3")
	r := d.ok("history", "team:one")
	_, hint, ok := strings.Cut(r.errOut, ": bonito ")
	if !ok {
		t.Fatalf("missing restore command in %q", r.errOut)
	}
	d.ok(strings.Fields(strings.Replace(hint, "PATH", "one", 1))...)
	d.reads("team", "one", "original")
	d.exits(ExitNotFound, "nothing", "cat", "Drive:one")
}

func TestRestoreOfAColonPathNeverTheWrongDrive(t *testing.T) {
	d := twoDrives(t)
	d.at("team", "plans/theirs", "theirs")
	d.ok("put", "--drive", "Drive", filepath.Join(folder(t, map[string]string{"f": "mine"}), "f"), "./team:plans/a.txt")
	d.ok("rm", "-r", "--drive", "team", "plans")
	d.ok("rm", "-r", "./team:plans")

	r := d.exits(ExitUsage, "can mean two things", "restore", "team:plans")
	if !strings.Contains(r.errOut, "add --drive Drive.") || !strings.Contains(r.errOut, "--drive team plans") {
		t.Fatalf("%+v", r)
	}
	d.exits(ExitNotFound, "", "ls", "--drive", "team", "plans")
	info, err := d.drive.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	d.exits(0, " on the drive team. To take that back: bonito undo --drive local/"+info.ID+" ", "restore", "--drive", "team", "plans")
	d.reads("team", "plans/theirs", "theirs")
	d.exits(0, " on the drive Drive. ", "restore", "--drive", "Drive", "team:plans")
	d.reads("Drive", "team:plans/a.txt", "mine")
}

func TestNewNameThatReadsAsAMissingDrive(t *testing.T) {
	d := twoDrives(t)
	d.at("Drive", "a.md", "x")
	file := filepath.Join(folder(t, map[string]string{"f": "new"}), "f")
	root := folder(t, map[string]string{"f": "new"})

	if r := bonito(d.vars, "typed", "put", "-", "Nope:x.md"); r.status != ExitNotFound || !strings.Contains(r.errOut, "there is no drive Nope") || !strings.Contains(r.errOut, "add --drive Drive") {
		t.Fatalf("%+v", r)
	}
	for _, args := range [][]string{
		{"put", file, "Nope:x.md"}, {"put", file, "Nope:"}, {"put", file, "Nope:dir/x.md"}, {"put", "-r", root, "Nope:e"},
		{"mv", "a.md", "Nope:b.md"}, {"mkdir", "made", "Nope:made"}, {"restore", "--rev", "1", "--to", "Nope:c.md", "a.md"}, {"import", root, "Nope:e"},
	} {
		d.exits(ExitNotFound, "there is no drive Nope", args...)
	}
	if r := d.exits(0, "a.md", "ls"); strings.Contains(r.out, "Nope") || strings.Contains(r.out, "made") {
		t.Fatalf("%+v", r)
	}

	// Also after the name of a server.
	server := computer(d.vars).saved(t).Name
	d.exits(ExitNotFound, "there is no drive "+server+"/Nope", "put", file, server+"/Nope:x.md")
	if r := d.exits(0, "a.md", "ls", "-r"); strings.Contains(r.out, "Nope") {
		t.Fatalf("%+v", r)
	}
	d.ok("put", file, "./"+server+"/Nope:x.md")
	d.ok("put", "--replace", file, server+"/Nope:x.md")

	// Said in full, the name is meant.
	d.ok("put", "--drive", "Drive", file, "Nope:x.md")
	d.ok("put", file, "./Other:y.md")
	d.ok("mkdir", "./Some:folder")
	d.ok("put", "--replace", file, "Nope:x.md")
	d.ok("put", file, "Some:folder/z.md")
	d.ok("mv", "Some:folder/z.md", "Some:folder/w.md")
	d.ok("put", file, "docs/10:30.md")
	d.reads("Drive", "Nope:x.md", "new")
}

func TestMistypedDriveServerOrDraftIsNotAName(t *testing.T) {
	d := twoDrives(t)
	if _, err := d.owner.CreateDrive(t.Context(), "Café"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(folder(t, map[string]string{"f": "new"}), "f")
	root := folder(t, map[string]string{"f": "new"})
	for _, args := range [][]string{
		{"put", file, "Local/team:x"}, {"put", file, "lcoal/team:x"}, {"put", file, "local/Team:x"},
		{"put", file, "team/nodraft:y.bin"}, {"put", file, "local/team/nodraft:y"}, {"mkdir", "Local/team:m"},
		{"import", root, "Local/team:p"}, {"import", root, "team/nodraft:p"}, {"import", root, "Team/p"},
		{"import", root, "Café/p"}, {"import", root, "Local/p"},
	} {
		d.exits(ExitNotFound, "there is no d", args...)
	}
	if r := d.ok("ls"); r.out != "" {
		t.Fatalf("%+v", r)
	}
	d.ok("put", file, "dir/10:30")
	d.ok("put", "--drive", "Drive", file, "Local/team:x")
	d.ok("put", file, "./team/nodraft:y")
}
