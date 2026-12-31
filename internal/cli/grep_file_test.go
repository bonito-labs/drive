package cli

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestGrepFileOnTheWire(t *testing.T) {
	d := newDesk(t)
	for i := range 20 {
		d.at("team", fmt.Sprintf("logs/%02d.txt", i), strings.Repeat("hit elsewhere\n", 500))
	}
	d.at("team", "logs/today.txt", "start\nhit here\n")

	w := wireGrep(d)
	got := d.ok("grep", "hit", "logs/today.txt")
	if got.out != "logs/today.txt:2:hit here\n" || got.errOut != "" {
		t.Errorf("stdout %q, stderr %q", got.out, got.errOut)
	}
	if !slices.Equal(w.limits, []int{0}) || !slices.Equal(w.sizes, []int{1}) {
		t.Errorf("got %d grep requests with limits %v and pages %v, want one default request with one match", len(w.limits), w.limits, w.sizes)
	}
}

func TestGrepFileWithGlob(t *testing.T) {
	d := newDesk(t)
	const file = "note[12]*?.md"
	d.at("team", file, "hit here\n")
	d.at("team", "note1a.md", "hit lookalike\n")
	d.at("team", "binary.md", "hit\x00\n")
	d.at("team", "docs/"+file, "hit first\nhit second\n")
	d.at("team", "docs/other.md", "hit elsewhere\n")
	d.at("team", "docs/other.txt", "hit elsewhere\n")

	d.fails("file pattern is not valid", "grep", "-g", "[z-a]", "hit", file)
	d.fails("search pattern is not valid", "grep", "-g", "*.txt", "(", file)

	for _, c := range []struct {
		args   []string
		status int
		out    string
		sizes  []int
		counts int
	}{
		{[]string{"-c", "hit", file}, 0, file + ":1\n", nil, 1},
		{[]string{"-g", "docs/*.md", "--limit", "1", "hit", "docs/" + file}, 0, "docs/" + file + ":1:hit first\n", []int{2}, 0},
		{[]string{"-g", "*.txt", "hit", "docs/" + file}, ExitFailed, "", nil, 0},
	} {
		w := wireGrep(d)
		got := d.run(append([]string{"grep"}, c.args...)...)
		if got.status != c.status || got.out != c.out || got.errOut != "" {
			t.Errorf("%q got %+v, want status %d and output %q", c.args, got, c.status, c.out)
		}
		if len(w.limits) > 1 || !slices.Equal(w.sizes, c.sizes) || w.counts != c.counts {
			t.Errorf("%q got %d requests with pages %v and %d counts, want pages %v and %d", c.args, len(w.limits), w.sizes, w.counts, c.sizes, c.counts)
		}
	}
}
