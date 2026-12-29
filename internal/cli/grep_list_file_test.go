package cli

import (
	"slices"
	"testing"
)

func TestGrepListFileOnTheWire(t *testing.T) {
	d := newDesk(t)
	const file = "note[12]*?.md"
	text, _ := numbered(file, 2350)
	d.at("team", "note1a.md", "k sibling\n")
	d.at("team", "docs/"+file, "k nested\n")
	d.at("team", file, text)

	for _, c := range []struct {
		args []string
		out  string
	}{
		{[]string{"-l", "k", file}, file + "\n"},
		{[]string{"-l", "-c", "-C", "3", "--json", "k", file}, `{"path":"note[12]*?.md"}` + "\n"},
	} {
		w := wireGrep(d)
		got := d.ok(append([]string{"grep"}, c.args...)...)
		if got.out != c.out || got.errOut != "" {
			t.Errorf("%q got %+v, want %q", c.args, got, c.out)
		}
		if !slices.Equal(w.limits, []int{1}) || !slices.Equal(w.sizes, []int{1}) {
			t.Errorf("%q got limits %v and pages %v, want one request for one match", c.args, w.limits, w.sizes)
		}
	}
}
