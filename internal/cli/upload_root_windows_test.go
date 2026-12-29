package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestUploadChosenJunction(t *testing.T) {
	dir := folder(t, map[string]string{
		"real/a": "ok", "other/b": "skip",
		"real/.git/config": "private", "real/.env": "local",
	})
	t.Chdir(dir)
	for _, p := range [][2]string{
		{"one", "real"}, {"two", "one"}, {"real/inner", "other"},
		{"hidden", "real/.git"}, {"again", "hidden"}, {"loop", "loop"},
	} {
		if out, err := exec.Command("cmd", "/d", "/c", "mklink",
			"/J", filepath.FromSlash(p[0]), filepath.Join(dir, p[1])).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	for _, cmd := range [][]string{{"put", "-r"}, {"import"}} {
		r := newRig(t)
		useDrive(t, r, "team")
		r.expect(ExitFailed, "", "named .git", append(cmd, "again", "in")...)
		if r.seq() != 0 {
			t.Fatal("uploaded a local-only folder")
		}
		if code, _, msg := r.cli("", append(cmd, "two", "in")...); code != 0 {
			t.Fatal(msg)
		}
		r.expect(0, "in/\nin/a\n", "", "ls", "-r")
		r.expect(0, "ok", "", "cat", "in/a")
	}
	info, err := os.Lstat("loop")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := walkRoot("loop", info); err == nil || !strings.Contains(err.Error(), "too many links") {
		t.Fatal(err)
	}
}

func TestPutListsTheFolderItReads(t *testing.T) {
	dir := folder(t, map[string]string{"photos/other": "skip"})
	besides(t, dir, "photos ")
	actual := `\\?\` + dir + `\photos `
	if err := os.WriteFile(actual+`\chosen`, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"PHOTOS~1", "PHOTOS~2"} {
		short := filepath.Join(dir, name)
		if _, err := os.Stat(short); err != nil || !opensSame(t, short, actual) {
			continue
		}
		r := newRig(t)
		r.expect(0, "in/chosen rev 1\n", "", "put", "-r", short, "in")
		r.expect(0, "ok", "", "cat", "in/chosen")
		return
	}
	t.Skip("this disk gives no short names")
}
