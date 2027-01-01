package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMountAppendLog(t *testing.T) {
	c := newComputer(t)
	for _, path := range []string{"", "/absolute", "events/../other", "./outside", "trailing/"} {
		if r := c.run("mount", "--append-log", path, "Drive"); r.status == 0 || !strings.Contains(r.errOut, "append-log") {
			t.Errorf("accepted %q or failed for another reason: %+v", path, r)
		}
	}
	t.Setenv(pretendMounts, "1")
	showFolders(t)
	c["HOME"] = filepath.Join(os.Getenv("HOME"), "person")
	c.ok(t, "up", "--no-login")
	t.Cleanup(func() { c.run("unmount", "--all", "--force") })
	c.ok(t, "unmount", "--all")
	c.ok(t, "mount", "--no-login", "--append-log", "a b.csv", "--append-log", "a.jsonl", "--append-log", "a b.csv", "Drive")
	rs := mountRecords(c["BONITO_HOME"])
	if len(rs) != 1 || !slices.Equal(rs[0].AppendLogs, []string{"a b.csv", "a.jsonl"}) {
		t.Fatalf("background mount did not save both paths: %+v", rs)
	}
	if got := rs[0].command(); got != "bonito mount --append-log 'a b.csv' --append-log a.jsonl Drive" {
		t.Errorf("restart command: %s", got)
	}
	c.ok(t, "mount", "--no-login", "--append-log", "a b.csv", "--append-log", "a.jsonl", "Drive")
	if r := c.run("mount", "--no-login", "--append-log", "another", "Drive"); r.status == 0 || !strings.Contains(r.errOut, "unmount") {
		t.Errorf("another directory policy on a live mount: %+v", r)
	}
}
