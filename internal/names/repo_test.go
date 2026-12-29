package names

import (
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

var repositoryNames = []string{
	".git", ".GIT", ".Git", ".git.", ".git ", ".git . .", "git~1", "GIT~1.", ".git::$INDEX_ALLOCATION", ".git:x", ".git .:y",
	".g\u200cit", "\ufeff.git", ".gi\u200dt\u200f", ".git\u206a", `x\.git`, `.git\config`, `a\GIT~1 \b`,
	".hg", ".Jj", ".SVN.", ".bzr", ".\u017fvn", "hg~1",
}

var ordinaryNames = []string{
	".gitattributes", ".gitmodules", ".gitignore", ".github", "git", "a.git", ".git-old", ".gitx", "x.git.", " .git", "git~2", ".hgignore", "_git", ". git", "..git",
}

func TestRepository(t *testing.T) {
	for _, name := range repositoryNames {
		if !Repository(name) {
			t.Errorf("Repository(%q) = false", name)
		}
		if !Local("a/" + name + "/b") {
			t.Errorf("Local(%q) = false", name)
		}
		if err := Allow("a/" + name + "/b"); api.CodeOf(err) != api.CodeBadName {
			t.Errorf("Allow(%q) = %v, want bad_name", name, err)
		}
	}
	for _, name := range ordinaryNames {
		if Repository(name) || Allow("a/"+name) != nil {
			t.Errorf("Repository(%q) = true", name)
		}
	}
}

func FuzzRepository(f *testing.F) {
	for _, name := range append(repositoryNames, ordinaryNames...) {
		f.Add(name)
	}
	f.Fuzz(func(t *testing.T, name string) {
		got := Repository(name)
		// The ways another system spells the same name never change the answer.
		same := []string{strings.ToUpper(name), "x\\" + name, "\u200c" + name}
		if !strings.ContainsAny(name, `\:`) {
			same = append(same, name+".", name+" ", name+"::$DATA")
		}
		for _, other := range same {
			if got && !Repository(other) {
				t.Errorf("Repository(%q) is true and of %q false", name, other)
			}
		}
		// git's own comparisons, for a name without separators.
		low := strings.ToLower(name)
		for _, dotgit := range []string{".git", "git~1"} {
			if rest, ok := strings.CutPrefix(low, dotgit); ok && !strings.Contains(name, `\`) {
				rest = strings.TrimLeft(rest, ". ")
				if (rest == "" || rest[0] == ':') && !got {
					t.Errorf("Repository(%q) = false, and Windows takes it for %s", name, dotgit)
				}
			}
		}
	})
}
