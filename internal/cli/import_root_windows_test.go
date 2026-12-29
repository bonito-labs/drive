package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// besides makes folders that only \\?\ can name, next to the ones Windows opens instead.
func besides(t *testing.T, root string, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		dir = `\\?\` + root + `\` + dir
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
	}
}

func opensSame(t *testing.T, a, b string) bool {
	t.Helper()
	x, err := os.Stat(a)
	if err != nil {
		t.Fatal(err)
	}
	y, err := os.Stat(b)
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(x, y)
}

func TestImportRootWindowsReadsAsAnother(t *testing.T) {
	needGit(t)
	root := folder(t, map[string]string{"photos/sibling.txt": "s", "outer/photos/sibling.txt": "s"})
	for _, repo := range []string{root + `\photos`, root + `\outer\photos`} {
		gitRun(t, repo, "init", "-q", "-b", "main")
		gitRun(t, repo, "add", "-A")
		gitRun(t, repo, "commit", "-q", "-m", "sibling")
	}
	besides(t, root, `photos.`, `photos `, `outer.`, `outer.\photos`)

	r := newRig(t)
	useDrive(t, r, "team")
	for i, c := range []struct{ local, named, sibling string }{
		{root + `\photos.`, `photos.`, `photos`},
		{root + `\photos `, `photos `, `photos`},
		{root + `\outer.\photos`, `outer.\photos`, `outer\photos`},
		{`\\?\` + root + `\outer.\photos`, `outer.\photos`, `outer\photos`},
	} {
		// What would be read is the sibling, not the folder that was named.
		full, err := filepath.Abs(c.local)
		if err != nil {
			t.Fatal(err)
		}
		if !opensSame(t, full, root+`\`+c.sibling) || opensSame(t, full, `\\?\`+root+`\`+c.named) {
			t.Fatalf("%q does not open the sibling", c.local)
		}
		for j, args := range [][]string{{c.local}, {"--dry-run", c.local}, {"--git", c.local}, {"--dry-run", "--git", c.local}} {
			r.expect(1, "", "Nothing was uploaded.", append(append([]string{"import"}, args...), fmt.Sprintf("team/bad%d-%d", i, j))...)
		}
	}
	if r.seq() != 0 {
		t.Errorf("seq %d", r.seq())
	}

	// The siblings themselves still go.
	t.Chdir(root + `\outer`)
	for i, local := range []string{root + `\photos`, `\\?\` + root + `\photos`, `photos\`, `.\photos\.`, `..\photos`} {
		for _, git := range []bool{false, true} {
			args, to := []string{local}, fmt.Sprintf("%d-%v", i, git)
			if git {
				args = []string{"--git", local}
			}
			before := r.seq()
			if status, out, errOut := r.cli("", append([]string{"import", "--dry-run"}, append(args, "team/"+to)...)...); status != 0 || r.seq() != before {
				t.Errorf("dry run of %q: %d %q %q, seq %d", args, status, out, errOut, r.seq())
			}
			if status, out, errOut := r.cli("", append([]string{"import"}, append(args, "team/"+to)...)...); status != 0 {
				t.Errorf("%q: %d %q %q", args, status, out, errOut)
			} else if got := r.read(to + "/sibling.txt"); got != "s" {
				t.Errorf("%q: %q", args, got)
			}
		}
	}
}

func TestImportRootShortNameOfAnother(t *testing.T) {
	root := folder(t, map[string]string{"photos/sibling.txt": "s"})
	besides(t, root, `photos `)
	short := ""
	for _, name := range []string{`\PHOTOS~1`, `\PHOTOS~2`} {
		if _, err := os.Stat(root + name); err == nil && opensSame(t, root+name, `\\?\`+root+`\photos `) {
			short = root + name
		}
	}
	if short == "" {
		t.Skip("this disk gives no short names")
	}
	r := newRig(t)
	useDrive(t, r, "team")
	for _, local := range []string{short, `\\?\` + short} {
		r.expect(1, "", "Nothing was uploaded.", "import", local, "team/in")
		r.expect(1, "", "Nothing was uploaded.", "import", "--dry-run", local, "team/in")
	}
	if r.seq() != 0 {
		t.Errorf("seq %d", r.seq())
	}
}
