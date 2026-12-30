package search_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/search"
)

func TestGrepResumeKeepsContextAcrossPages(t *testing.T) {
	text := strings.Repeat("x\r\n", 4096) + "first\r\nitem A\r\nitem B\nlast"
	src := newFiles(text)
	opt := api.GrepOptions{Pattern: "^item [A-Z]$", Limit: 1, Context: 2}
	first, err := search.Grep(t.Context(), src, opt)
	if err != nil || first.Cursor == "" || len(first.Matches) != 1 || first.Matches[0].Line != 4098 {
		t.Fatalf("first: %+v, %v", first, err)
	}
	opt.Cursor = first.Cursor
	last, err := search.Grep(t.Context(), src, opt)
	if err != nil || !last.Complete || len(last.Matches) != 1 {
		t.Fatalf("last: %+v, %v", last, err)
	}
	m := last.Matches[0]
	if m.Line != 4099 || m.Text != "item B" || !slices.Equal(m.Before, []string{"first", "item A"}) || !slices.Equal(m.After, []string{"last"}) {
		t.Fatalf("resumed at %+v", m)
	}
	// A later revision may have fewer lines or binary data before the cursor.
	for _, changed := range []string{"item A", "\x00" + text} {
		page, err := search.Grep(t.Context(), newFiles(changed), opt)
		if err != nil || !page.Complete || len(page.Matches) != 0 || page.Skipped != strings.Count(changed, "\x00") {
			t.Fatalf("changed: %+v, %v", page, err)
		}
	}
}

func BenchmarkGrepDensePages(b *testing.B) {
	src := newFiles(strings.Repeat("func (m *Message) GetReference() string { return m.Reference }\n", 10_000))
	b.ReportAllocs()
	for b.Loop() {
		opt := api.GrepOptions{Pattern: `^func .* GetReference\(\)`, Limit: api.MaxPage}
		for lines := 0; ; {
			page, err := search.Grep(b.Context(), src, opt)
			if err != nil || len(page.Matches) == 0 || page.Matches[0].Line != lines+1 {
				b.Fatal(lines, err)
			}
			lines += len(page.Matches)
			if page.Complete {
				if lines != 10000 {
					b.Fatal(lines)
				}
				break
			}
			opt.Cursor = page.Cursor
		}
	}
}

func BenchmarkGrepLongLine(b *testing.B) {
	// A compact JSON export, with one relevant value near the end.
	text := `{"events":[` + strings.Repeat(`{"status":"ok"},`, 65536) + `{"status":"TIMEOUT"}]}`
	src := newFiles(text)
	for _, tc := range []struct {
		name string
		opt  api.GrepOptions
	}{
		{"Literal", api.GrepOptions{Pattern: "TIMEOUT"}},
		{"Alternatives", api.GrepOptions{Pattern: "TIMEOUT|FAILED"}},
		{"Fold", api.GrepOptions{Pattern: "timeout", IgnoreCase: true}},
		{"Count", api.GrepOptions{Pattern: "(TIMEOUT|FAILED)", Count: true}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(text)))
			for b.Loop() {
				page, err := search.Grep(b.Context(), src, tc.opt)
				if err != nil || len(page.Matches)+len(page.Counts) != 1 {
					b.Fatal(page, err)
				}
			}
		})
	}
}
