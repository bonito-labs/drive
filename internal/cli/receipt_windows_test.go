package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/bonito-labs/drive/internal/config"
)

// The shells run a copy of this binary as bonito.exe. Show the argv that
// actually reached Go in ASCII, independent of the console's code page.
func init() {
	if os.Getenv("BONITO_TEST_RECEIPT") == "1" {
		fmt.Printf("argv: %+q\n", os.Args[1:])
		os.Exit(Main(context.Background(), os.Args[1:]))
	}
}

func TestWindowsRecoveryCommands(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bonito.exe"), exe, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, shell := range []string{"powershell.exe", "cmd.exe"} {
		for _, server := range []string{"local", "Équipe d'Ann", "L’équipe", "R&D (Ops) ^2"} {
			t.Run(shell+"/"+server, func(t *testing.T) {
				testWindowsRecoveryCommands(t, dir, shell, server)
			})
		}
	}
}

func testWindowsRecoveryCommands(t *testing.T, dir, shell, server string) {
	const (
		drive   = "Café 東京"
		draft   = "Révision 二"
		note    = "plan été.txt"
		report  = "進捗 débuts.txt"
		file    = "Ann's notes/資料 é.bin"
		after   = "two\r\n\x00\xff"
		edited  = "draft\x00漢字\n"
		deleted = "\x00\xffrésumé\r\n"
	)
	d, other := newDesk(t), newDesk(t)
	d.ok("drive", "rename", "team", drive)
	if err := config.Update(d.getenv, func(c *config.Config) error {
		c.Servers[0].Name = server
		c.Default = server + "/" + drive
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	d.at(drive, note, "one")
	d.at(drive, note, after)
	undo := d.ok("undo", "2", "--yes").out
	d.reads(drive, note, "one")
	d.ok("draft", "new", draft)
	d.at(drive+"/"+draft, report, edited)
	first := draftShown(t, d, draft)
	accept := d.ok("draft", "accept", draft, "--yes").out
	d.reads(drive, report, edited)
	reopen := d.ok("draft", "drop", draft).errOut
	d.ok("draft", "new", draft)
	d.at(drive+"/"+draft, report, "newer draft with the same name")
	d.ok("draft", "drop", draft)
	d.at(drive, file, deleted)

	// Save a checkpoint before the file is deleted and the default changes.
	entry, err := d.drive.Stat(t.Context(), file)
	if err != nil {
		t.Fatal(err)
	}
	m, err := d.drive.Manifest(t.Context(), entry.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(t.TempDir(), "Ann's copy 資料.bin")
	var get strings.Builder
	c := fileCall{env: Env{Getenv: d.getenv, Stderr: &get}}
	stopped := &resumeDrive{Drive: d.drive, finalErr: context.Canceled}
	if err := c.saveDownload(t.Context(), stopped, m, local, true); err == nil {
		t.Fatal("expected an interrupted download")
	}
	restore := d.ok("rm", file).errOut

	// Reuse the drive name here and on a second server. A misplaced undo
	// would find commits 3 and 4, and a restore the same deleted path.
	d.ok("drive", "rename", drive, "old")
	d.ok("drive", "create", drive)
	other.ok("drive", "rename", "team", drive)
	for _, target := range []*desk{d, other} {
		target.at(drive, note, "a")
		target.at(drive, note, "b")
		target.at(drive, note, "keep")
		target.at(drive, report, "keep this too")
		target.at(drive, file, "stay deleted")
		target.ok("rm", "--drive", drive, file)
	}
	second := computer(other.vars).saved(t)
	second.Name = "other"
	if err := config.Update(d.getenv, func(c *config.Config) error {
		c.Set(second)
		c.Default = "other/" + drive
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	printed := func(receipt, command string) string {
		t.Helper()
		i := strings.Index(receipt, "bonito "+command+" ")
		if i < 0 {
			t.Fatalf("missing %s command in %q", command, receipt)
		}
		return strings.TrimSpace(receipt[i:])
	}
	run := func(line string, args ...string) {
		t.Helper()
		var cmd *exec.Cmd
		if shell == "cmd.exe" {
			// Give cmd /c the printed line verbatim, including its quotes.
			cmd = exec.CommandContext(t.Context(), shell)
			cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /s /c "` + line + `"`}
		} else {
			cmd = exec.CommandContext(t.Context(), shell, "-NoProfile", "-NonInteractive", "-Command", line+"; exit $LASTEXITCODE")
		}
		cmd.Dir = dir
		cmd.Env = []string{
			"PATH=" + dir, "PATHEXT=.EXE", "BONITO_TEST_RECEIPT=1",
			"BONITO_HOME=" + d.vars["BONITO_HOME"], "BONITO_DRIVE=" + server + "/" + drive,
			"USERPROFILE=" + d.vars["USERPROFILE"], "TEMP=" + dir, "TMP=" + dir,
			"LOCALAPPDATA=" + dir, "APPDATA=" + dir, "GOMAXPROCS=" + os.Getenv("GOMAXPROCS"),
		}
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), fmt.Sprintf("argv: %+q", args)) {
			t.Errorf("%s: want argv %+q, got %s (%v)", line, args, out, err)
		}
	}

	// Add only non-interactive confirmation or the requested PATH.
	ref := server + "/" + first.Drive
	run(printed(get.String(), "get"), "get", "--resume", "--drive", ref, "--file-id", entry.ID, "--rev", fmt.Sprint(entry.Rev), "--", local)
	if data, err := os.ReadFile(local); err != nil || string(data) != deleted {
		t.Fatalf("resumed bytes: %q, %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(local), getPartName(local))); !os.IsNotExist(err) {
		t.Fatalf("checkpoint left after retry: %v", err)
	}
	run(printed(undo, "undo")+" --yes", "undo", "--drive", ref, "3", "--yes")
	run(printed(accept, "undo")+" --yes", "undo", "4", "--drive", ref, "--yes")
	run(printed(reopen, "draft reopen"), "draft", "reopen", first.ID, "--drive", ref)
	line, ok := strings.CutSuffix(printed(restore, "restore"), " PATH brings one back.")
	if !ok {
		t.Fatalf("no PATH in %q", restore)
	}
	run(line+` "`+file+`"`, "restore", "--drive", ref, file)

	d.reads(server+"/old", note, after)
	d.exits(ExitNotFound, "nothing", "cat", "--drive", server+"/old", report)
	d.reads(server+"/old/"+draft, report, edited)
	d.reads(server+"/old", file, deleted)
	for _, name := range []string{server + "/" + drive, "other/" + drive} {
		d.reads(name, note, "keep")
		d.reads(name, report, "keep this too")
		d.exits(ExitNotFound, "nothing", "cat", "--drive", name, file)
	}
}

func TestWindowsRecoveryUnquotableAlias(t *testing.T) {
	d := newDesk(t)
	for _, alias := range []string{"$HOME", "%TEMP%", "!TEMP!", "a`b", "a\"b", "a\u201cb", "a\nb"} {
		if err := config.Update(d.getenv, func(c *config.Config) error {
			c.Servers[0].Name = alias
			c.Default = alias + "/team"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		c := fileCall{env: Env{Getenv: d.getenv}, drive: alias + "/team"}
		if got := c.takeBackDrive("drv_original"); got != `"<saved server name>/drv_original"` {
			t.Errorf("alias %q produced %q", alias, got)
		}
	}
}
