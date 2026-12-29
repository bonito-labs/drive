package search_test

import (
	"context"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"os"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/search"
)

// made is a drive like the large one whose files are made again at each read,
// for sizes that would not fit the disk.
type made struct {
	onDisk
	words []string
	text  map[int32]int // number to length
}

func (m *made) content(n, size int) string {
	r := rand.New(rand.NewPCG(uint64(n), 77))
	c := &corpus{r: r, words: m.words, any: rand.NewZipf(r, 1.07, 2, uint64(len(m.words)-1))}
	var b strings.Builder
	b.Grow(size + 256)
	ext, at, put := r.IntN(5), r.IntN(size), planted(n)
	for b.Len() < size {
		if put != "" && b.Len() >= at {
			b.WriteString("\n" + put)
			put = ""
		}
		if ext < 3 {
			c.code(&b)
		} else {
			c.prose(&b)
		}
	}
	return b.String() + put
}

func (m *made) Read(_ context.Context, f search.File, buf []byte) ([]byte, error) {
	m.reads.Add(1)
	var n int
	fmt.Sscanf(f.ID, "f_%d", &n)
	if text, ok := m.newer[n]; ok {
		return append(buf[:0], text...), nil
	}
	return append(buf[:0], m.content(n, m.text[int32(n)])...), nil
}

func generateMade(t testing.TB) (*made, int64) {
	files, bytes := scaleSize(t)
	m := &made{words: newCorpus().words, text: map[int32]int{}}
	var total int64
	for i := range files {
		size := bytes / files
		text := m.content(i, size)
		m.text[int32(i)] = size
		ext := 3
		if rand.New(rand.NewPCG(uint64(i), 77)).IntN(5) < 3 {
			ext = 0
		}
		s := stored{N: int32(i), Rev: 1, Size: int64(len(text)), Group: int16(i % 1000), Ext: int8(ext)}
		hex.Decode(s.CID[:], []byte(cid(text)))
		m.stored = append(m.stored, s)
		total += s.Size
	}
	sortStored(m.stored)
	return m, total
}

type searchKind struct {
	name    string
	queries []api.SearchOptions
}

func searchKinds(c *corpus) []searchKind {
	rare := func(i int) string { return c.words[3000+i*137] }
	mid := func(i int) string { return c.words[200+i*31] }
	top := func(i int) string { return c.words[i] }
	kind := func(name string, f func(i int) string) searchKind {
		k := searchKind{name: name}
		for i := range 7 {
			k.queries = append(k.queries, api.SearchOptions{Query: f(i)})
		}
		return k
	}
	filtered := kind("glob or folder", func(i int) string { return mid(i) + " " + rare(i+30) })
	for i := range filtered.queries {
		if i%2 == 0 {
			filtered.queries[i].Glob = []string{"*.md", "p1*/**/*.go", "*.ts", "p03/**"}[i/2]
		} else {
			filtered.queries[i].Folder = []string{"p07", "p11/d03", "p02"}[i/2]
		}
	}
	return []searchKind{
		kind("1 rare", func(i int) string {
			return []string{"zyzzyvaquartz", "QXJZ031", rare(1), rare(2), rare(3), rare(4), rare(5)}[i]
		}),
		kind("2-4 rare", func(i int) string {
			q := rare(10+i) + " " + rare(40+i)
			for j := range i % 3 {
				q += " " + rare(70+i+j*10)
			}
			return q
		}),
		kind("1 common", func(i int) string {
			return []string{top(0), top(1), top(3), "return", "func", "err", "string"}[i]
		}),
		kind("common + rare", func(i int) string {
			return []string{"return " + rare(1), "func " + rare(2) + " error", top(1) + " " + rare(3), "if err " + rare(4) + " zyzzyvaquartz",
				top(0) + " " + top(2) + " " + rare(5), "type struct " + rare(6), "nil " + mid(1) + " " + rare(7) + " " + rare(8)}[i]
		}),
		kind("2-4 common", func(i int) string {
			return []string{"return err", "func string error", "if err return nil", top(0) + " " + top(1), "type struct json", "the " + top(2), "err nil return func"}[i]
		}),
		kind("identifier", func(i int) string {
			return []string{"conn_timeout_ms", "connTimeoutMs", mid(1) + "_" + mid(2), mid(3) + "." + strings.ToUpper(mid(4)[:1]) + mid(4)[1:], rare(9) + "_" + rare(10), top(1) + "_" + top(2), "conn.timeout"}[i]
		}),
		kind("phrase rare", func(i int) string {
			return []string{`"zyzzyvaquartz marker"`, `"released on" 2026`, `"ticket QXJZ031"`, `"` + rare(1) + " " + rare(2) + `"`, `"` + mid(5) + " " + rare(3) + `"`, `"café ÀÉ"`, `"after review" ` + rare(4)}[i]
		}),
		kind("phrase common", func(i int) string {
			return []string{`"if err"`, `"return err"`, `"` + top(0) + " " + top(1) + `"`, `"func string"`, `"err != nil"`, `"the ` + top(0) + `"`, `"return nil" ` + mid(2)}[i]
		}),
		kind("exclusion", func(i int) string {
			return []string{rare(1) + " -return", mid(3) + " -func", "zyzzyvaquartz -nothinghere", top(2) + " -err", rare(2) + " -" + rare(3), "return -err", "marker -zyzzyvaquartz"}[i]
		}),
		kind("no match", func(i int) string {
			return []string{"xylophagous", "kkqqzz zzqqkk", "qqqq_wwww", "nothing0 here0", "@xyzzyq", "0xdeadbeef", "plughxyz"}[i]
		}),
		filtered,
	}
}

type scaled interface {
	search.Source
	save(n int, text string)
}

func (d *onDisk) save(n int, text string) {
	s := &d.stored[n%len(d.stored)]
	s.Rev, s.Size = s.Rev+1, int64(len(text))
	hex.Decode(s.CID[:], []byte(cid(text)))
	if d.newer == nil {
		d.newer = map[int]string{}
	}
	d.newer[int(s.N)] = text
	d.changes = append(d.changes, api.Change{Seq: int64(2 + len(d.changes)), Kind: api.OpPut, Entry: s.entry()})
}

// TestScaleSearch measures ranked search on a large drive. BONITO_LAZY=1 makes
// the files as they are read; BONITO_INDEX keeps the index from run to run.
func TestScaleSearch(t *testing.T) {
	if os.Getenv("BONITO_SCALE") != "1" {
		t.Skip("set BONITO_SCALE=1")
	}
	var src scaled
	var disk *onDisk
	var total int64
	start := time.Now()
	if os.Getenv("BONITO_LAZY") == "1" {
		m, n := generateMade(t)
		src, disk, total = m, &m.onDisk, n
	} else {
		d, n := generate(t)
		src, disk, total = d, d, n
	}
	files := len(disk.stored)
	t.Logf("%d files, %d MiB, ready in %v", files, total>>20, time.Since(start).Round(time.Second))

	dir := os.Getenv("BONITO_INDEX")
	if dir == "" {
		dir = t.TempDir()
	}
	x, err := search.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	disk.x = x
	if x.Stats().Docs == 0 {
		start = time.Now()
		x.Warm(src)
		x.Wait()
		built := time.Since(start)
		s := x.Stats()
		if s.LastError != nil {
			t.Fatal(s.LastError)
		}
		t.Logf("build %v: %d docs in %d segments, %d MiB (%.1f%% of the text)", built.Round(100*time.Millisecond), s.Docs, s.Segments, s.Bytes>>20, 100*float64(s.Bytes)/float64(total))
	}
	x.Close()
	disk.x = nil
	before := heap()
	start = time.Now()
	if x, err = search.Open(dir); err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	disk.x = x
	opened, index := time.Since(start), heap()-before
	if _, err := x.Listing(t.Context(), "drive", disk); err != nil {
		t.Fatal(err)
	}
	listing := heap() - before - index
	perFile := func(mib float64) float64 { return mib * (1 << 20) / float64(files) }
	s := x.Stats()
	t.Logf("%d docs, %d segments, %d MiB (%.1f%%); reopen %v; heap index %.0f B/file, listing %.0f B/file",
		s.Docs, s.Segments, s.Bytes>>20, 100*float64(s.Bytes)/float64(total), opened.Round(time.Millisecond), perFile(index), perFile(listing))

	if name := os.Getenv("BONITO_PROFILE"); name != "" {
		f, err := os.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := pprof.StartCPUProfile(f); err != nil {
			t.Fatal(err)
		}
		defer pprof.StopCPUProfile()
	}

	var table strings.Builder
	fmt.Fprintf(&table, "\n%-16s %7s %7s %7s %8s %7s %7s\n", "kind", "p50 ms", "p95 ms", "max ms", "total", "reads", "partial")
	var all []time.Duration
	for _, k := range searchKinds(newCorpus()) {
		var took []time.Duration
		matched, reads, partial := 0, int64(0), 0
		for range 3 {
			for _, opt := range k.queries {
				disk.reads.Store(0)
				start := time.Now()
				page, err := x.Search(t.Context(), src, opt)
				if err != nil {
					t.Fatalf("%+v: %v", opt, err)
				}
				d := time.Since(start)
				took = append(took, d)
				matched += page.Total
				reads += disk.reads.Load()
				if !page.Complete {
					partial++
				}
				if d > 300*time.Millisecond {
					t.Logf("slow: %q: %v, total %d, %d reads", opt.Query, d.Round(time.Millisecond), page.Total, disk.reads.Load())
				}
			}
		}
		if k.name != "phrase common" {
			all = append(all, took...)
		}
		n := len(took)
		fmt.Fprintf(&table, "%-16s %7s %7s %7s %8d %7d %7d\n", k.name, ms(quantile(took, .5)), ms(quantile(took, .95)), ms(quantile(took, 1)), matched/n, reads/int64(n), partial)
	}
	fmt.Fprintf(&table, "%-16s %7s %7s %7s\n", "all but phrase c.", ms(quantile(all, .5)), ms(quantile(all, .95)), ms(quantile(all, 1)))
	t.Log(table.String())

	// One file is saved, and searched for at once.
	var took, before2 []time.Duration
	for i := range 9 {
		word := fmt.Sprintf("freshlysaved%dword", i)
		start := time.Now()
		if _, err := x.Search(t.Context(), src, api.SearchOptions{Query: word}); err != nil {
			t.Fatal(err)
		}
		before2 = append(before2, time.Since(start))
		src.save(i*7919+13, word+"\n")
		start = time.Now()
		page, err := x.Search(t.Context(), src, api.SearchOptions{Query: word})
		took = append(took, time.Since(start))
		if err != nil || page.Total != 1 {
			t.Fatalf("the saved file: %+v %v", page, err)
		}
	}
	t.Logf("search before a commit p50 %s ms; right after it p50 %s max %s ms", ms(quantile(before2, .5)), ms(quantile(took, .5)), ms(quantile(took, 1)))
}
