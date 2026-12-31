package search_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/search"
)

// blockFiles can also read files by the block, as a drive can.
type blockFiles struct {
	*files
	blocks atomic.Int64 // read, whole reads included
	fail   error        // of ReadBlocks
}

func (f *blockFiles) Read(ctx context.Context, file search.File, buf []byte) ([]byte, error) {
	f.blocks.Add(api.BlockCount(file.Size))
	return f.files.Read(ctx, file, buf)
}

func (f *blockFiles) ReadBlocks(_ context.Context, file search.File, first, last int64, buf []byte) ([]byte, error) {
	if f.fail != nil {
		return buf, f.fail
	}
	f.blocks.Add(last - first)
	text := f.content[file.Path]
	return append(buf, text[first*api.BlockSize:min(last*api.BlockSize, int64(len(text)))]...), nil
}

func grepOf(src search.Source) func(context.Context, api.GrepOptions) (api.GrepPage, error) {
	return func(ctx context.Context, opt api.GrepOptions) (api.GrepPage, error) {
		return search.Grep(ctx, src, opt)
	}
}

// blockText has lines of all kinds around the edges of blocks and few elsewhere.
func blockText(r *rand.Rand, size int) string {
	kinds := []string{"hit", "a hit\r", "HIT é", "日本 hit 日本", "", "\r", "miss", "é", strings.Repeat("日", 3000) + "hit", strings.Repeat("x", 700)}
	filler := strings.Repeat("nothing to see 日本 on this line of the log\n", 200)
	var b strings.Builder
	for b.Len() < size {
		if edge := b.Len() % api.BlockSize; edge > 10_000 && edge < api.BlockSize-20_000 {
			b.WriteString(filler)
			if r.IntN(20) == 0 {
				b.WriteString("a hit in the middle\n")
			}
			continue
		}
		b.WriteString(kinds[r.IntN(len(kinds))])
		b.WriteByte('\n')
	}
	if r.IntN(2) == 0 {
		b.WriteString("the last hit")
	}
	return b.String()
}

func TestGrepPagesByBlockMatchWholeReads(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 9))
	long := strings.Repeat("pad ", api.BlockSize/4)
	texts := []string{
		blockText(r, 2*api.BlockSize+100),
		blockText(r, 2*api.BlockSize),
		"hit 1\nhit 2\n" + long + long + "hit 3" + long + "\nhit 4\n\nhit 5",
		strings.Repeat("hit\n", 5) + strings.Repeat("y", api.BlockSize-21) + "\nhit\nhit\n" + long + "\nhit\n",
	}
	for i, text := range texts {
		src := newFiles()
		src.put("a", "hit before\n")
		src.put("big", text)
		src.put("z", "hit after\n")
		lines := 0
		for line := range strings.Lines(text) {
			if strings.Contains(line, "hit") {
				lines++
			}
		}
		for _, opt := range []api.GrepOptions{
			{Pattern: "hit", Limit: 70},
			{Pattern: "hit", Limit: 90, Context: 3},
			{Pattern: "hit", Limit: 200, Context: api.MaxContext},
			{Pattern: "HIT|日本$", IgnoreCase: true, Limit: 30},
			{Pattern: `^\w* ?hit$`, Limit: 41, Context: 1},
			{Pattern: "^$", Limit: 50, Context: 2},
		} {
			got, skipped := pages(t, grepOf(&blockFiles{files: src}), opt)
			opt.Limit = api.MaxPage
			want, _ := pages(t, grepOf(src), opt)
			if skipped != 0 || !reflect.DeepEqual(got, want) {
				t.Fatalf("text %d, %+v: %d lines, want %d", i, opt, len(got), len(want))
			}
			if opt.Pattern == "hit" && len(got) != lines+2 {
				t.Fatalf("text %d, %+v: %d lines, want %d", i, opt, len(got), lines+2)
			}
		}
	}
}

func TestGrepPagesReadABigFileOnce(t *testing.T) {
	const line = "an ERROR on every line of a long log, so that it takes many pages to show\n"
	text := strings.Repeat(line, 3*api.BlockSize/len(line))
	src := &blockFiles{files: newFiles(text)}
	n, found, opt := 0, 0, api.GrepOptions{Pattern: "ERROR", Limit: api.MaxPage}
	for ; n == 0 || opt.Cursor != ""; n++ {
		page, err := search.Grep(t.Context(), src, opt)
		if err != nil {
			t.Fatal(err)
		}
		found += len(page.Matches)
		opt.Cursor = page.Cursor
	}
	if want := strings.Count(text, "\n"); found != want {
		t.Fatalf("%d lines, want %d", found, want)
	}
	// The first page reads all of it. A later one reads the block it is in, and
	// the next when it reaches that.
	if got, most := src.blocks.Load(), int64(3+n+3); got > most {
		t.Errorf("%d pages read %d blocks, want at most %d", n, got, most)
	}
}

func TestGrepResumesInWhatTheFileHoldsNow(t *testing.T) {
	filler := strings.Repeat("filler\n", api.BlockSize/7)
	text := filler + "hit 1\nhit 2\nhit 3\n"
	opt := api.GrepOptions{Pattern: "hit", Limit: 1}
	first, err := search.Grep(t.Context(), &blockFiles{files: newFiles(text)}, opt)
	if err != nil || len(first.Matches) != 1 {
		t.Fatal(first, err)
	}
	line := first.Matches[0].Line
	opt.Cursor, opt.Limit = first.Cursor, 10
	for name, changed := range map[string]string{
		"same":    text,
		"longer":  "one\ntwo\n" + text,
		"shorter": "hit",
		"binary":  "\x00" + text,
		"empty":   "",
	} {
		// A cursor of an older server has the line alone.
		for _, cursor := range []string{first.Cursor, fmt.Sprintf("f00000\x00%09d", line)} {
			opt.Cursor = cursor
			want, err := search.Grep(t.Context(), newFiles(changed), opt)
			if err != nil {
				t.Fatal(err)
			}
			got, err := search.Grep(t.Context(), &blockFiles{files: newFiles(changed)}, opt)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%s: %+v, %v, want %+v", name, got, err, want)
			}
		}
	}

	// An offset that no page gave must not break the search.
	for _, at := range []int64{1, 3, api.BlockSize, api.BlockSize + 1, int64(len(text)) - 1, int64(len(text)), int64(len(text)) + 1, 1<<63 - 1} {
		opt.Cursor = fmt.Sprintf("f00000\x00%d\x00%d\x00%s", line, at, cid(text))
		if _, err := search.Grep(t.Context(), &blockFiles{files: newFiles(text)}, opt); err != nil {
			t.Errorf("offset %d: %v", at, err)
		}
	}
	for _, bad := range []string{"\x00", "\x000\x00", "\x00-1\x00", "\x00x\x00", "\x001\x00\x00"} {
		opt.Cursor = "f00000\x001" + bad
		if _, err := search.Grep(t.Context(), newFiles(text), opt); api.CodeOf(err) != api.CodeInvalid {
			t.Errorf("cursor %q: %v", opt.Cursor, err)
		}
	}

	opt.Cursor = first.Cursor
	broken := errors.New("disk")
	if _, err := search.Grep(t.Context(), &blockFiles{files: newFiles(text), fail: broken}, opt); !errors.Is(err, broken) {
		t.Errorf("a failed read: %v", err)
	}
	gone := &blockFiles{files: newFiles(text), fail: api.Errorf(api.CodeNotFound, "gone")}
	if page, err := search.Grep(t.Context(), gone, opt); err != nil || len(page.Matches) != 0 || !page.Complete {
		t.Errorf("a purged file: %+v, %v", page, err)
	}
}

func TestGrepResumesAtTheEnd(t *testing.T) {
	for _, end := range []string{"hit", "hit\n", "hit\r\n"} {
		src := newFiles()
		src.put("big", strings.Repeat("filler\n", api.BlockSize/7+1)+end)
		src.put("next", "hit\n")
		got, skipped := pages(t, grepOf(&blockFiles{files: src}), api.GrepOptions{Pattern: "hit", Limit: 1})
		if len(got) != 2 || got[1].Path != "next" || skipped != 0 {
			t.Errorf("%q: %+v, %d skipped", end, got, skipped)
		}
	}
}

// Every line a page shows is one the pattern matches, whatever the blocks.
func TestGrepPagesByBlockAgainstRegexp(t *testing.T) {
	text := blockText(rand.New(rand.NewPCG(5, 5)), 2*api.BlockSize+4096)
	re := regexp.MustCompile(`(?i)\bhit\b.*`)
	var want []int
	n := 0
	for line := range strings.Lines(text) {
		if n++; re.MatchString(strings.TrimRight(line, "\r\n")) {
			want = append(want, n)
		}
	}
	found, _ := pages(t, grepOf(&blockFiles{files: newFiles(text)}), api.GrepOptions{Pattern: re.String(), Limit: 17})
	var got []int
	for _, m := range found {
		got = append(got, m.Line)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%d lines, want %d", len(got), len(want))
	}
}
