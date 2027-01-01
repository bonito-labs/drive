package names

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestClean(t *testing.T) {
	if got, err := Clean("notes/café.md"); err != nil || got != "notes/café.md" {
		t.Fatalf("Clean = %q, %v", got, err)
	}
	for _, bad := range []string{"", "/a", "a/", "a//b", ".", "a/../b", "a\x00b", "a\nb", "\xff", strings.Repeat("a", 256), strings.Repeat("a/", 2100) + "a"} {
		if _, err := Clean(bad); api.CodeOf(err) != api.CodeBadName {
			t.Errorf("Clean(%.20q) = %v, want bad_name", bad, err)
		}
	}
}

func TestNamesThatMislead(t *testing.T) {
	for _, bad := range []string{"invoice\u202egpj.exe", "a\u2028b", "a\u2029b", "a\u2066b", "a/b\u202d/c"} {
		if _, err := Clean(bad); api.CodeOf(err) != api.CodeBadName {
			t.Errorf("Clean(%q) = %v, want bad_name", bad, err)
		}
	}
	for _, fine := range []string{"שלום.txt", "a\u200eb", "👩\u200d💻.md"} {
		if _, err := Clean(fine); err != nil {
			t.Errorf("Clean(%q) = %v", fine, err)
		}
	}
	if got := Text("a\x1b[2Jb\n\tc\u202e"); got != "a[2Jb\n\tc" {
		t.Errorf("Text = %q", got)
	}
	if got := Line("a\x1b]0;x\a\n\tc"); got != "a]0;xc" {
		t.Errorf("Line = %q", got)
	}
}

func TestFold(t *testing.T) {
	for _, pair := range [][2]string{{"README.md", "readme.MD"}, {"CAFÉ", "café"}, {"straße", "STRASSE"}} {
		if Fold(pair[0]) != Fold(pair[1]) {
			t.Errorf("%q and %q should collide", pair[0], pair[1])
		}
	}
	if Fold("a") == Fold("b") {
		t.Error("a and b should not collide")
	}
}

func TestLocal(t *testing.T) {
	for p, want := range map[string]bool{
		"app/.git/config": true, "node_modules/x": true, ".env": true, "a/.env.local": true, "._x": true, ".DS_Store": true, ".claude/.cc-writes": true, ".claude/settings.json": false,
		"a/.env.example": false, ".gitignore": false, "environment.md": false, "targets/x": false,
	} {
		if Local(p) != want {
			t.Errorf("Local(%q) = %v", p, !want)
		}
	}
}

func TestGlob(t *testing.T) {
	for _, c := range []struct {
		pattern, path string
		want          bool
	}{
		{"*.md", "a.md", true}, {"*.md", "x/y/a.md", true}, {"*.md", "a.mdx", false},
		{"docs/*.md", "docs/a.md", true}, {"docs/*.md", "docs/x/a.md", false}, {"docs/**/*.md", "docs/a.md", true},
		{"docs/**/*.md", "docs/x/y/a.md", true}, {"docs/**", "docs/x/y", true}, {"docs/**", "docsx/y", false},
		{"[ab].txt", "a.txt", true}, {"[!ab].txt", "a.txt", false}, {"[!ab].txt", "c.txt", true}, {"café?.md", "café1.md", true},
	} {
		re, err := Glob(c.pattern)
		if err != nil {
			t.Fatal(err)
		}
		if re.MatchString(c.path) != c.want {
			t.Errorf("Glob(%q) on %q = %v", c.pattern, c.path, !c.want)
		}
	}
}

func TestConflictNormalizesAfterRemovingDirectionalMarks(t *testing.T) {
	got := Conflict("plan.md", "Jose\u202e\u0301", "2026-12-25", 1)
	if got != "plan (conflict Jos\u00e9 2026-12-25).md" {
		t.Errorf("Conflict = %+q", got)
	}
}

func TestConflict(t *testing.T) {
	for _, who := range []string{"A\u2028da", "A\u2029da", "A\u202eda", "A\u2066da"} {
		got := Conflict("plan.md", who, "2026-12-25", 1)
		if _, err := Clean(got); err != nil || got != "plan (conflict Ada 2026-12-25).md" {
			t.Errorf("conflict copy for %q: %q, %v", who, got, err)
		}
	}
	for _, name := range []string{"a." + strings.Repeat("x", 250), strings.Repeat("é", 120) + "." + strings.Repeat("x", 12), "." + strings.Repeat("y", 254)} {
		got := Conflict(name, strings.Repeat("ö", 200), "2026-12-25", 12)
		if _, err := Clean(got); err != nil || got == name {
			t.Errorf("Conflict(%.10q) = %q: %v", name, got, err)
		}
	}
	if got := Conflict("plan.md", "Ada: laptop", "2026-12-25", 1); got != "plan (conflict Ada laptop 2026-12-25).md" {
		t.Error(got)
	}
	if got := Conflict(".zshrc", "Ada", "2026-12-25", 2); got != ".zshrc (conflict Ada 2026-12-25 2)" {
		t.Error(got)
	}
	long := Conflict(strings.Repeat("é", 125)+".md", "Ada", "2026-12-25", 1)
	if _, err := Clean(long); err != nil || !strings.HasSuffix(long, ".md") {
		t.Errorf("%q: %v", long, err)
	}
}

func TestNegatedClassStaysInsideOneName(t *testing.T) {
	for _, pattern := range []string{"docs[^x]a.md", "docs[!x]a.md"} {
		re, err := Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		if re.MatchString("docs/a.md") || !re.MatchString("docs-a.md") || re.MatchString("docsxa.md") {
			t.Errorf("%s gave %s", pattern, re)
		}
	}
}
