package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExportGitKeepsIgnoredFiles(t *testing.T) {
	needGit(t)
	for _, c := range []struct{ name, rule, mine, added, same string }{
		{"info/exclude", "exclude", "secret", "secret", ""},
		{"gitignore of the drive", "drive", "secret", "secret", ""},
		{"global excludes", "global", "secret", "secret", ""},
		{"same content", "exclude", "secret", "secret", "theirs"},
		{"file where a folder comes", "exclude", "secret", "secret/inside", ""},
		{"folder where a file comes", "exclude", "secret/mine", "secret", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.write("a", "1")
			if c.rule == "drive" {
				r.write(".gitignore", "secret\n")
			}
			repo := filepath.Join(t.TempDir(), "copy")
			export := func() (int, string, string) { return r.cli("", "export", "--git", repo) }
			if n, _, err := export(); n != 0 {
				t.Fatalf("first export: %d %q", n, err)
			}
			put := func(file, data string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			switch c.rule {
			case "exclude":
				put(filepath.Join(repo, ".git", "info", "exclude"), "secret\n")
			case "global":
				put(filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "git", "ignore"), "secret\n")
			}
			mine := filepath.Join(repo, filepath.FromSlash(c.mine))
			text := "mine"
			if c.same != "" {
				text = c.same
			}
			put(mine, text)
			r.write("a", "2")
			r.write(c.added, "theirs")
			for range 2 {
				n, _, errOut := export()
				if got, err := os.ReadFile(mine); string(got) != text || n != ExitFailed || !strings.Contains(errOut, "is in the way") {
					t.Fatalf("export: %d %q, file %q %v", n, errOut, got, err)
				}
			}
			if err := os.RemoveAll(filepath.Join(repo, "secret")); err != nil {
				t.Fatal(err)
			}
			if n, _, errOut := export(); n != 0 {
				t.Fatalf("after moving it: %d %q", n, errOut)
			}
			for name, want := range map[string]string{"a": "2", c.added: "theirs"} {
				if got, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(name))); string(got) != want {
					t.Fatalf("%s not brought up to date: %q %v", name, got, err)
				}
			}
		})
	}
}
