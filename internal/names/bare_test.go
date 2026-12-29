package names

import "testing"

func TestLayout(t *testing.T) {
	for _, c := range []struct {
		paths []string
		head  string
		want  bool
	}{
		{[]string{"a/HEAD", "a/objects", "a/refs"}, "a/HEAD", true},
		{[]string{"HEAD", "objects/x", "refs/heads/y"}, "HEAD", true},
		{[]string{"a/HEAD", "a/commondir"}, "a/HEAD", true},
		{[]string{"a/head", "A/Objects", "a/REFS"}, "a/head", true},
		{[]string{"a/HE\u200cAD", "a/objects.", "a/refs "}, "a/HE\u200cAD", true},
		{[]string{"a/HEAD", "a/objects"}, "a/HEAD", false},
		{[]string{"a/HEAD", "a/objects", "refs"}, "a/HEAD", false},
		{[]string{"a/HEAD", "b/objects", "b/refs"}, "a/HEAD", false},
		{[]string{"a/HEAD", "a/objects", "a/refs"}, "a/objects", false},
		{[]string{"a/HEAD.md", "a/objects", "a/refs"}, "a/HEAD.md", false},
	} {
		l := Layout{}
		for _, p := range c.paths {
			l.Add(p)
		}
		if got := l.Head(c.head); got != c.want {
			t.Errorf("%q in %q: %v", c.head, c.paths, got)
		}
	}
}
