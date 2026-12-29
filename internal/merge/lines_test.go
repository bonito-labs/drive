package merge

import (
	"fmt"
	"math/rand/v2"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// both checks a merge in both directions. Want "" means it must be refused.
func both(t *testing.T, name, base, ours, theirs, want string) {
	t.Helper()
	for _, sides := range [][2]string{{ours, theirs}, {theirs, ours}} {
		got, why := merge(name, []byte(base), []byte(sides[0]), []byte(sides[1]))
		if (why != "") != (want == "") || why == "" && string(got) != want {
			t.Fatalf("%s %s\nbase   %q\nours   %q\ntheirs %q\ngot    %q\nwant   %q", name, why, base, sides[0], sides[1], got, want)
		}
	}
}

// rounds is how often a random test runs: fewer in the gate, all of them otherwise.
func rounds(n int) int {
	if testing.Short() {
		return n / 5
	}
	return n
}

func TestLines(t *testing.T) {
	for _, c := range []struct{ name, base, ours, theirs, want string }{
		{"a.txt", "a\nb\nc\n", "A\nb\nc\n", "a\nb\nC\n", "A\nb\nC\n"},
		{"a.txt", "a\nb\nc\nd\n", "a\nX\nc\nd\n", "a\nY\nc\nd\n", ""},
		{"a.txt", "a\nb\nc\nd\n", "a\nX\nc\nd\n", "a\nb\nY\nd\n", ""},
		{"a.txt", "a\nb\nc\nd\n", "a\nc\nd\n", "a\nX\nc\nd\n", ""},
		// The same edit on both sides counts once.
		{"a.txt", "a\nb\nc\nd\n", "a\nX\nc\nd\n", "a\nX\nc\nD\n", "a\nX\nc\nD\n"},
		// Which of two equal lines was deleted is unknown, so an edit beside either is unclear.
		{"a.txt", "x\nx\ny\nz\n", "x\ny\nz\n", "X\nx\ny\nz\n", ""},
		{"a.txt", "x\nx\ny\nz\n", "x\ny\nz\n", "x\nx\ny\nZ\n", "x\ny\nZ\n"},
		// One side moved a paragraph that the other moved elsewhere.
		{"a.txt", "p one\n1\n2\n3\n4\n", "1\n2\np one\n3\n4\n", "1\n2\n3\n4\np one\n", ""},
		// Both added the same thing in different places.
		{"a.py", "a\nb\nc\n", "import json\na\nb\nc\n", "a\nb\nimport json\nc\n", ""},
		{"a.go", "a\nb\nc\n", "}\na\nb\nc\n", "a\nb\n}\nc\n", "}\na\nb\n}\nc\n"},
		// How a line ends is a part of it.
		{"a.txt", "a\nb\nc\n", "a\r\nb\r\nc\r\n", "a\nb\nC\n", ""},
		{"a.txt", "a\r\nb\nc\n", "A\r\nb\nc\n", "a\r\nb\nC\r\n", "A\r\nb\nC\r\n"},
		{"a.txt", "a\r\nb\r\nc\r\n", "A\r\nb\r\nc\r\n", "a\r\nb\r\nC\r\n", "A\r\nb\r\nC\r\n"},
		{"a.txt", "a\nb\nc", "a\nb\nc\n", "a\nb\nc\nd\n", ""},
		{"a.txt", "a\nb\nc", "A\nb\nc", "a\nb\nc\n", "A\nb\nc\n"},
		{"a.txt", "a\nb\nc", "a\nb\nc\nd", "A\nb\nc", "A\nb\nc\nd"},
		{"a.txt", "\xEF\xBB\xBFa\nb\nc\n", "A\nb\nc\n", "\xEF\xBB\xBFa\nb\nC\n", "A\nb\nC\n"},
		{"a.txt", "a\nb\nc\n", "", "a\nb\nC\n", ""},
		{"a.txt", "", "a\n", "b\n", ""},
		{"Makefile", "a\nb\nc\n", "A\nb\nc\n", "a\nb\nC\n", "A\nb\nC\n"},
		{"a.log", "1\n2\n", "1\nx\n2\n", "1\ny\n2\n", ""},
		{"a.svg", "<a>\n<b/>\n<c/>\n<d/>\n</a>\n", "<a>\n<B/>\n<c/>\n<d/>\n</a>\n", "<a>\n<b/>\n<c/>\n<D/>\n</a>\n", "<a>\n<B/>\n<c/>\n<D/>\n</a>\n"},
		{"a.svg", "<a>\n<b/>\n<c/>\n<d/>\n</a>\n", "<e>\n<b/>\n<c/>\n<d/>\n</e>\n", "<a>\n<b/>\n</a><a>\n<d/>\n</a>\n", ""},
		// Not text, or text whose parts depend on each other.
		{"a.txt", "a\nb\nc\n", "A\nb\nc\n", "a\nb\nC\x00\n", ""},
		{"a.txt", "a\nb\nc\n", "A\nb\nc\n", "a\nb\nC\xff\n", ""},
		{"a.png", "a\nb\nc\n", "A\nb\nc\n", "a\nb\nC\n", ""},
		{"fix.patch", "a\nb\nc\n", "A\nb\nc\n", "a\nb\nC\n", ""},
		{"package-lock.json", "[\n1,\n2,\n3]", "[\n0,\n2,\n3]", "[\n1,\n2,\n4]", ""},
	} {
		both(t, c.name, c.base, c.ours, c.theirs, c.want)
	}
}

// edit changes a few lines at random.
func edit(r *rand.Rand, lines []string, alphabet int) []string {
	out := append([]string{}, lines...)
	for range 1 + r.IntN(3) {
		i := r.IntN(len(out) + 1)
		word := fmt.Sprintf("l%d", r.IntN(alphabet))
		switch {
		case r.IntN(3) == 0 || i == len(out):
			out = append(out[:i], append([]string{word}, out[i:]...)...)
		case r.IntN(2) == 0:
			out[i] = word
		default:
			out = append(out[:i], out[i+1:]...)
		}
	}
	return out
}

func random(r *rand.Rand, size, alphabet int) (base, ours, theirs []string) {
	for range r.IntN(size + 1) {
		base = append(base, fmt.Sprintf("l%d", r.IntN(alphabet)))
	}
	return base, edit(r, base, alphabet), edit(r, base, alphabet)
}

// scripts lists every shortest way to turn a into b, as the index in b of each kept line.
func scripts(a, b []string) [][]int {
	n, m := len(a), len(b)
	best := make([][]int, n+1)
	for i := range best {
		best[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			best[i][j] = max(best[i+1][j], best[i][j+1])
			if a[i] == b[j] {
				best[i][j] = max(best[i][j], 1+best[i+1][j+1])
			}
		}
	}
	var all [][]int
	var walk func(i, j int, kept []int)
	walk = func(i, j int, kept []int) {
		if i == n {
			all = append(all, append([]int{}, kept...))
			return
		}
		if best[i+1][j] == best[i][j] {
			walk(i+1, j, append(kept, -1))
		}
		for k := j; k < m; k++ {
			if a[i] == b[k] && 1+best[i+1][k+1] == best[i][j] {
				walk(i+1, k+1, append(kept, k))
			}
		}
	}
	walk(0, 0, nil)
	return all
}

// mergeLines is the merge of lines alone, without the checks.
func mergeLines(base, ours, theirs []string) (merged []string, ok bool) {
	j := &job{kind: &kind{}, left: maxWork, all: [3][]string{base, ours, theirs}}
	if j.weave() != "" {
		return nil, false
	}
	for _, l := range j.out {
		merged = append(merged, l.text)
	}
	return merged, true
}

func numbers(all []string) (units []int32) {
	for _, text := range all {
		n := int32(0)
		fmt.Sscanf(text, "l%d", &n)
		units = append(units, n)
	}
	return units
}

// TestAlign compares with every shortest script, written out.
func TestAlign(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 1))
	for range rounds(20000) {
		a, b, _ := random(r, 7, 3)
		want := slices.Clone(scripts(a, b)[0])
		for _, other := range scripts(a, b) {
			for i := range want {
				if want[i] != other[i] {
					want[i] = -1
				}
			}
		}
		settle(want, numbers(a), numbers(b))
		if got := (&job{left: maxWork}).align(numbers(a), numbers(b)); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("align %v %v\ngot  %v\nwant %v", a, b, got, want)
		}
	}
}

// diff3 merges with one chosen script per side, the way a usual tool does.
func diff3(base, ours, theirs []string, o, t []int) (string, bool) {
	var out []string
	b, i, j := 0, 0, 0
	for b <= len(base) {
		nextO, nextT := len(ours), len(theirs)
		e := b
		for ; e < len(base); e++ {
			if o[e] >= 0 && t[e] >= 0 {
				nextO, nextT = o[e], t[e]
				break
			}
		}
		was, mine, other := fmt.Sprint(base[b:e]), fmt.Sprint(ours[i:nextO]), fmt.Sprint(theirs[j:nextT])
		switch {
		case mine == other || was == other:
			out = append(out, ours[i:nextO]...)
		case was == mine:
			out = append(out, theirs[j:nextT]...)
		default:
			return "", false
		}
		if e < len(base) {
			out = append(out, base[e])
		}
		b, i, j = e+1, nextO+1, nextT+1
	}
	return strings.Join(out, " "), true
}

// TestSomeShortest checks that a merge is that of a pair of shortest diffs.
func TestSomeShortest(t *testing.T) {
	r := rand.New(rand.NewPCG(2, 2))
	merged := 0
	for range rounds(30000) {
		base, ours, theirs := random(r, 9, 3+r.IntN(8))
		got, ok := mergeLines(base, ours, theirs)
		back, backOK := mergeLines(base, theirs, ours)
		if ok != backOK || !slices.Equal(got, back) {
			t.Fatalf("not symmetric: %v %v %v\n%v\n%v", base, ours, theirs, got, back)
		}
		if !ok {
			continue
		}
		merged++
		agreed := false
		for _, o := range scripts(base, ours) {
			for _, th := range scripts(base, theirs) {
				want, clear := diff3(base, ours, theirs, o, th)
				agreed = agreed || clear && want == strings.Join(got, " ")
			}
		}
		if !agreed {
			t.Fatalf("base   %v\nours   %v\ntheirs %v\ngot    %v", base, ours, theirs, got)
		}
	}
	if merged < rounds(5000) {
		t.Fatalf("only %d merges", merged)
	}
}

// TestLinesAsGit checks that lines are merged only if git merges them, and to the
// same text.
func TestLinesAsGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not here")
	}
	r := rand.New(rand.NewPCG(9, 9))
	dir, merged := t.TempDir(), 0
	text := func(lines []string) string { return strings.Join(append(lines[:len(lines):len(lines)], ""), "\n") }
	for i := range rounds(1500) {
		base, ours, theirs := random(r, 9+i%2*30, 3+r.IntN(8)+i%2*12)
		got, ok := mergeLines(base, ours, theirs)
		if !ok {
			continue
		}
		merged++
		if want, clean := gitMerge(t, dir, versions{text(base), text(ours), text(theirs)}); !clean || text(got) != want {
			t.Fatalf("base   %v\nours   %v\ntheirs %v\ngot    %v\ngit    %v %q", base, ours, theirs, got, clean, want)
		}
	}
	if merged < rounds(500) {
		t.Fatalf("only %d merges", merged)
	}
}
