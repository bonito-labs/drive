package history

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// patch applies hunks the way a patch tool would.
func patch(from string, hunks []Hunk) (string, error) {
	lines := cutLines([]byte(from))
	var out strings.Builder
	at, written := 0, 0
	for _, h := range hunks {
		start := h.FromLine
		if h.FromCount > 0 {
			start--
		}
		for ; at < start; at++ {
			out.WriteString(lines[at])
			written++
		}
		to := h.ToLine
		if h.ToCount > 0 {
			to--
		}
		if to != written {
			return "", fmt.Errorf("hunk says line %d, it is %d", h.ToLine, written)
		}
		from, count := 0, 0
		for _, l := range h.Lines {
			text := l.Text
			if !l.Open {
				text += "\n"
			}
			if l.Op != "+" {
				if lines[at] != text {
					return "", fmt.Errorf("line %d is %q, the hunk has %q", at+1, lines[at], text)
				}
				at++
				from++
			}
			if l.Op != "-" {
				out.WriteString(text)
				count++
				written++
			}
		}
		if from != h.FromCount || count != h.ToCount {
			return "", fmt.Errorf("wrong counts in %+v", h)
		}
	}
	for ; at < len(lines); at++ {
		out.WriteString(lines[at])
	}
	return out.String(), nil
}

func TestDiffPatches(t *testing.T) {
	r := rand.New(rand.NewPCG(6, 6))
	text := func(words int) string {
		var out strings.Builder
		for range r.IntN(40) {
			fmt.Fprintf(&out, "%d\n", r.IntN(words))
		}
		s := out.String()
		if r.IntN(3) == 0 {
			s = strings.TrimSuffix(s, "\n")
		}
		return s
	}
	for range 20000 {
		a := text(1 + r.IntN(30))
		b := text(1 + r.IntN(30))
		if r.IntN(2) == 0 && len(a) > 0 {
			i := r.IntN(len(a))
			b = a[:i] + "x\n" + a[i:]
		}
		f := Against("a", []byte(a), []byte(b))
		got, err := patch(a, f.Hunks)
		if err != nil || got != b {
			t.Fatalf("%v\nfrom %q\nto   %q\ngot  %q\n%+v", err, a, b, got, f.Hunks)
		}
	}
	f := Against("a", []byte(lines(1, 20)), []byte(lines(1, 20, "10", "ten")))
	if f.Added != 1 || f.Removed != 1 || len(f.Hunks) != 1 || len(f.Hunks[0].Lines) != 8 || f.Hunks[0].FromLine != 7 {
		t.Fatalf("%+v", f)
	}
	big := Against("a", []byte(strings.Repeat("a\n", 100000)), []byte(strings.Repeat("b\n", 100000)))
	if big.Added != 100000 || big.Removed != 100000 {
		t.Fatalf("%d %d", big.Added, big.Removed)
	}
}

func TestDiffRevisions(t *testing.T) {
	ctx := context.Background()
	d := newDrive(t)
	one := d.write("a.md", "1\n2\n")
	d.write("a.md", "1\n3\n")
	e := d.entry("a.md")
	f, err := Diff(ctx, d, e.ID, one, 0)
	if err != nil || f.Summary != "1 line added, 1 line removed." || f.Kind != TextDiff || f.From.Rev != one {
		t.Fatalf("%v %+v", err, f)
	}
	picture := func(w, h int) string {
		var out bytes.Buffer
		if err := png.Encode(&out, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	small := d.write("p.png", picture(10, 20))
	large := d.write("p.png", picture(30, 40))
	if f, err = Diff(ctx, d, d.entry("p.png").ID, small, large); err != nil || f.Kind != BinaryDiff || !strings.Contains(f.Summary, "10 × 20 pixels, is") || !strings.Contains(f.Summary, "30 × 40") {
		t.Fatalf("%v %+v", err, f)
	}

	a, p := d.entry("a.md"), d.entry("p.png")
	seq := d.commit(
		api.Op{Kind: api.OpPut, Path: "d/new.md", Content: &api.Content{Size: 2, Inline: []byte("x\n")}},
		api.Op{Kind: api.OpDelete, ID: a.ID, Base: a.Rev},
		api.Op{Kind: api.OpMove, ID: p.ID, Base: p.Rev, To: "d/p.png"},
	)
	all, err := DiffCommit(ctx, d, seq)
	var got []string
	for _, f := range all {
		got = append(got, fmt.Sprint(f.Path, ": ", f.Summary))
	}
	if want := "[a.md: Deleted, 2 lines. d: New folder. d/new.md: New file, 1 line. d/p.png: Moved from p.png.]"; err != nil || fmt.Sprint(got) != want {
		t.Fatalf("%v\ngot  %v\nwant %v", err, got, want)
	}
}

func TestDiffLastUsesCommittedContent(t *testing.T) {
	ctx := context.Background()
	d := newDrive(t)
	const row = "worker-2,done\n"
	one := d.write("results.csv", row)
	id := d.entry("results.csv").ID
	put := func(base int64, n int) api.Op {
		data := bytes.Repeat([]byte(row), n)
		return api.Op{Kind: api.OpPut, ID: id, Base: base, Content: &api.Content{Size: int64(len(data)), Inline: data}}
	}
	check := func(from, to int64) {
		t.Helper()
		want, err := Diff(ctx, d, id, from, to)
		if err != nil || want.Kind != TextDiff || want.Added != 1 || want.Removed != 0 {
			t.Fatalf("diff %d to %d: %v %+v", from, to, err, want)
		}
		got, err := DiffLast(ctx, d, id)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("last edit: %v %+v, want %+v", err, got, want)
		}
	}

	two := d.commit(api.Op{Kind: api.OpMove, ID: id, Base: one, To: "report.csv"}, put(one, 2))
	check(one, two)
	three := d.move("report.csv", "final.csv")
	check(one, three)

	// Three rows occur only between ops until the next commit saves them.
	four := d.commit(put(three, 3), put(three, 2))
	check(one, four)
	five := d.write("final.csv", strings.Repeat(row, 3))
	check(four, five)
}
