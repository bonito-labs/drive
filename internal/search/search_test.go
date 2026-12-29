package search_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/search"
)

// searched is a drive whose Grep is the one under test.
type searched struct {
	api.Drive
	grep func(context.Context, search.Source, api.GrepOptions) (api.GrepPage, error)
}

func (s searched) Grep(ctx context.Context, opt api.GrepOptions) (api.GrepPage, error) {
	return s.grep(ctx, search.Over(s.Drive), opt)
}

func TestConformance(t *testing.T) {
	apitest.Run(t, apitest.GrantByPath, func(*testing.T) apitest.Open {
		m := apitest.NewMem("test")
		return func(_ *testing.T, g apitest.Grant) api.Drive { return searched{m.Open(g), search.Grep} }
	})
}

var ada = apitest.Grant{Actor: api.Actor{User: "u1", Name: "Ada"}}

func put(t testing.TB, d api.Drive, path, text string) api.Entry {
	t.Helper()
	base := int64(0)
	if e, err := d.Stat(t.Context(), path); err == nil {
		base = e.Rev
	}
	content, err := api.Upload(t.Context(), d, strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	done, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: path, Base: base, Content: content}}})
	if err != nil {
		t.Fatal(err)
	}
	return done.Results[0].Entry
}

var pieces = []string{
	"foo", "Foo", "FOO", "bar", "ba", "k", "K", "\u212a", "s", "\u017f", "é", "É", "日本", " ", "\t", ".", "0", "42", "\n", "\n", "\r\n", "\r", "needle", "x", "", "-", "_", "\v",
}

func randomText(r *rand.Rand, n int) string {
	var b strings.Builder
	for range r.IntN(n + 1) {
		b.WriteString(pieces[r.IntN(len(pieces))])
	}
	return b.String()
}

func randomPattern(r *rand.Rand, depth int) string {
	atoms := []string{"foo", "bar", "k", "K", "s", "é", "日", "ba", "fo", "needle", " ", "4", "[a-c]", "[^a]", "[kx]", `\d`, `\w`, `\s`, ".", "^", "$", `\b`, `\A`, `\z`, "(?i:Foo)", "(?i:ks)", "(?i:é)", `\r`, `\n`, "[\u017fa]", `\B`}
	if depth == 0 || r.IntN(4) == 0 {
		return atoms[r.IntN(len(atoms))]
	}
	a, b := randomPattern(r, depth-1), randomPattern(r, depth-1)
	switch r.IntN(8) {
	case 0:
		return "(" + a + "|" + b + ")"
	case 1:
		return "(" + a + ")?" + b
	case 2:
		return "(?:" + a + ")*" + b
	case 3:
		return "(" + a + ")+"
	case 4:
		return "(?:" + a + "){2,3}" + b
	default:
		return a + b
	}
}

// pages follows cursors to the end.
func pages(t testing.TB, grep func(context.Context, api.GrepOptions) (api.GrepPage, error), opt api.GrepOptions) (all []api.Match, skipped int) {
	t.Helper()
	for n := 0; ; n++ {
		page, err := grep(t.Context(), opt)
		if err != nil {
			t.Fatalf("%+v: %v", opt, err)
		}
		for _, m := range page.Matches {
			if len(m.Before) == 0 {
				m.Before = nil
			}
			if len(m.After) == 0 {
				m.After = nil
			}
			all = append(all, m)
		}
		skipped += page.Skipped
		if page.Complete != (page.Cursor == "") || opt.Limit > 0 && len(page.Matches) > opt.Limit {
			t.Fatalf("%+v: bad page %+v", opt, page)
		}
		if opt.Cursor = page.Cursor; opt.Cursor == "" {
			return all, skipped
		}
		if n > 10000 {
			t.Fatal("the pages never end")
		}
	}
}

// sameAsMem compares a search with the plain one of the in-memory drive.
func sameAsMem(t *testing.T, seed uint64, rounds int, open func(t *testing.T) func(context.Context, search.Source, api.GrepOptions) (api.GrepPage, error)) {
	r := rand.New(rand.NewPCG(seed, 7))
	d := apitest.NewMem("test").Open(ada)
	grep := open(t)
	for round := range rounds {
		for range 3 {
			text := randomText(r, 60)
			if r.IntN(12) == 0 {
				text += "\x00"
			}
			put(t, d, fmt.Sprintf("d%d/f%d.%s", r.IntN(3), r.IntN(8), []string{"md", "go"}[r.IntN(2)]), text)
		}
		for range 10 {
			opt := api.GrepOptions{
				Pattern: randomPattern(r, 3), IgnoreCase: r.IntN(2) == 0, Literal: r.IntN(6) == 0,
				Context: r.IntN(3), Limit: r.IntN(6), Glob: []string{"", "*.md", "d1/**"}[r.IntN(3)],
			}
			want, _ := pages(t, d.Grep, opt)
			got, _ := pages(t, searched{d, grep}.Grep, opt)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d round %d %+v:\n got %+v\nwant %+v", seed, round, opt, got, want)
			}
			opt.Limit = api.MaxPage
			_, want2 := pages(t, d.Grep, opt)
			if _, skipped := pages(t, searched{d, grep}.Grep, opt); skipped != want2 {
				t.Fatalf("%+v: skipped %d, want %d", opt, skipped, want2)
			}
		}
	}
}

func TestScanMatchesMem(t *testing.T) {
	for seed := range uint64(4) {
		sameAsMem(t, seed, 25, func(*testing.T) func(context.Context, search.Source, api.GrepOptions) (api.GrepPage, error) {
			return search.Grep
		})
	}
}

func TestCursorIsChecked(t *testing.T) {
	d := apitest.NewMem("test").Open(ada)
	for _, cursor := range []string{"x", "x\x00", "x\x00-1", "\x00a"} {
		if _, err := search.Grep(t.Context(), search.Over(d), api.GrepOptions{Pattern: "x", Cursor: cursor}); api.CodeOf(err) != api.CodeInvalid {
			t.Errorf("cursor %q: %v", cursor, err)
		}
	}
}

// A letter that must be in one case stays so beside one that may be in either.
func TestPartlyIgnoredCase(t *testing.T) {
	d := apitest.NewMem("test").Open(ada)
	put(t, d, "f", "Ab\nab\nAB\naB\n")
	for pattern, want := range map[string]int{`A(?i:b)`: 2, `A|(?i:b)`: 4, `(?:Ab|(?i:zz))`: 1, `(?i:a)B`: 2} {
		page, err := search.Grep(t.Context(), search.Over(d), api.GrepOptions{Pattern: pattern})
		if err != nil || len(page.Matches) != want {
			t.Errorf("%q: %d lines, want %d (%v)", pattern, len(page.Matches), want, err)
		}
	}
}

func TestCountsAddUpToTheMatches(t *testing.T) {
	r := rand.New(rand.NewPCG(4, 2))
	src := newFiles()
	src.put("bin", "foo\x00")
	for i := range 60 {
		src.put(fmt.Sprintf("f%02d", i), randomText(r, 60))
	}
	for _, pattern := range []string{"foo", "(?i)(foo|bar)", `(\d)?ba`, "(k)|s", "^(.*)$", "nothing"} {
		re := regexp.MustCompile(pattern)
		grep := func(ctx context.Context, opt api.GrepOptions) (api.GrepPage, error) {
			return search.Grep(ctx, src, opt)
		}
		all, skipped := pages(t, grep, api.GrepOptions{Pattern: pattern})
		want := map[string]int{}
		for _, m := range all {
			of := m.Path
			if re.NumSubexp() > 0 {
				of = re.FindStringSubmatch(m.Text)[1]
			}
			want[of]++
		}
		page, err := grep(t.Context(), api.GrepOptions{Pattern: pattern, Count: true, Limit: 1})
		if err != nil || len(page.Matches) > 0 || !page.Complete || page.Skipped != skipped {
			t.Fatalf("%s: %+v %v, want %d skipped", pattern, page, err, skipped)
		}
		got := map[string]int{}
		for _, c := range page.Counts {
			got[c.Of] = c.Lines
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", pattern, got, want)
		}
	}
}
