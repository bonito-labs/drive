package search_test

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"iter"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/search"
)

// scaleSize is how large TestScale's drive is: BONITO_FILES files of
// BONITO_BYTES bytes in all.
func scaleSize(t testing.TB) (files, bytes int) {
	read := func(name string, or int) int {
		s := os.Getenv(name)
		if s == "" {
			return or
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			t.Fatal(name, err)
		}
		return n
	}
	return read("BONITO_FILES", 100_000), read("BONITO_BYTES", 1<<30)
}

// stored is one file of the large drive, kept small as there are many.
type stored struct {
	N     int32
	Rev   int32
	Size  int64
	CID   [32]byte
	Group int16
	Ext   int8
}

var extensions = []string{"go", "go", "ts", "md", "txt", "bin"}

func (s stored) entry() api.Entry {
	return api.Entry{
		ID: fmt.Sprintf("f_%016d", s.N), Kind: api.File,
		Path: fmt.Sprintf("p%02d/d%02d/f%07d.%s", s.Group%20, s.Group/20, s.N, extensions[s.Ext]),
		CID:  hex.EncodeToString(s.CID[:]), Rev: int64(s.Rev), Size: s.Size,
	}
}

// onDisk is a drive whose content is one file per document, with the listing
// and the change feed that a search follows.
type onDisk struct {
	api.Drive
	dir     string
	stored  []stored // by path
	changes []api.Change
	x       *search.Index
	newer   map[int]string // content saved by the test, so that the corpus can be used again
	reads   atomic.Int64
}

func (d *onDisk) name(n int) string {
	return filepath.Join(d.dir, fmt.Sprintf("%04d", n/1000), strconv.Itoa(n))
}

func (d *onDisk) Info(context.Context) (api.DriveInfo, error) {
	return api.DriveInfo{Seq: int64(1 + len(d.changes))}, nil
}

func (d *onDisk) List(_ context.Context, opt api.ListOptions) (api.EntryPage, error) {
	from, _ := strconv.Atoi(opt.Cursor)
	to := min(from+10_000, len(d.stored))
	var page api.EntryPage
	for _, s := range d.stored[from:to] {
		page.Entries = append(page.Entries, s.entry())
	}
	if to < len(d.stored) {
		page.Cursor = strconv.Itoa(to)
	}
	return page, nil
}

func (d *onDisk) Changes(_ context.Context, after int64, _ int) (api.ChangePage, error) {
	return api.ChangePage{Changes: d.changes[after-1:], Next: int64(1 + len(d.changes))}, nil
}

func (d *onDisk) Files(ctx context.Context, folder, from string) iter.Seq2[search.File, error] {
	return func(yield func(search.File, error) bool) {
		l, err := d.x.Listing(ctx, "drive", d)
		if err != nil {
			yield(search.File{}, err)
			return
		}
		l.In(folder, from)(yield)
	}
}

func (d *onDisk) Read(_ context.Context, f search.File, buf []byte) ([]byte, error) {
	d.reads.Add(1)
	n, err := strconv.Atoi(f.ID[2:])
	if err != nil {
		return nil, err
	}
	if text, ok := d.newer[n]; ok {
		return append(buf[:0], text...), nil
	}
	file, err := os.Open(d.name(n))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	buf = slices.Grow(buf[:0], int(f.Size))[:f.Size]
	_, err = io.ReadFull(file, buf)
	return buf, err
}

type corpus struct {
	r           *rand.Rand
	words       []string
	common, any *rand.Zipf
}

func newCorpus() *corpus {
	r := rand.New(rand.NewPCG(2026, 12))
	syllables := strings.Fields("an ar be co de di en er es et ex fi ge in is it le lo ma me mo ne no on or pa pe po ra re ri ro se si so ta te ti to tu un ve vi wa wo zu ly ck st nd ng th sh ch qu")
	c := &corpus{r: r}
	seen := map[string]bool{}
	for len(c.words) < 60_000 {
		var w strings.Builder
		for range 1 + r.IntN(3) + r.IntN(2) {
			w.WriteString(syllables[r.IntN(len(syllables))])
		}
		if !seen[w.String()] {
			seen[w.String()] = true
			c.words = append(c.words, w.String())
		}
	}
	c.any = rand.NewZipf(r, 1.07, 2, uint64(len(c.words)-1))
	return c
}

func (c *corpus) word() string  { return c.words[c.any.Uint64()] }
func (c *corpus) title() string { w := c.word(); return strings.ToUpper(w[:1]) + w[1:] }

func (c *corpus) code(b *strings.Builder) {
	switch c.r.IntN(8) {
	case 0:
		fmt.Fprintf(b, "func %s%s(%s %s) error {\n", c.word(), c.title(), c.word(), c.title())
	case 1:
		fmt.Fprintf(b, "\t%s := %s.%s(%s, %d)\n", c.word(), c.word(), c.title(), c.word(), c.r.IntN(5000))
	case 2:
		b.WriteString("\tif err != nil {\n\t\treturn err\n\t}\n")
	case 3:
		fmt.Fprintf(b, "\t// %s %s %s the %s %s.\n", c.title(), c.word(), c.word(), c.word(), c.word())
	case 4:
		fmt.Fprintf(b, "\treturn %s_%s[%d], nil\n", c.word(), c.word(), c.r.IntN(64))
	case 5:
		b.WriteString("}\n\n")
	case 6:
		fmt.Fprintf(b, "type %s%s struct {\n\t%s string `json:\"%s\"`\n}\n", c.title(), c.title(), c.title(), c.word())
	default:
		fmt.Fprintf(b, "\t%s.%s = %q\n", c.word(), c.title(), c.word()+" "+c.word())
	}
}

func (c *corpus) prose(b *strings.Builder) {
	b.WriteString(c.title())
	for range 6 + c.r.IntN(16) {
		b.WriteByte(' ')
		b.WriteString(c.word())
	}
	b.WriteString([]string{". ", ".\n", ".\n\n", ", and then "}[c.r.IntN(4)])
}

// planted are the lines that the rare queries look for, each in a few files.
func planted(i int) string {
	switch {
	case i%9973 == 17:
		return "the zyzzyvaquartz marker, case " + fmt.Sprint(i) + "\n"
	case i%7919 == 23:
		return fmt.Sprintf("released on 2026-%02d-%02d after review\n", 1+i%12, 1+i%28)
	case i%12007 == 31:
		return fmt.Sprintf("ticket QXJZ%03d\n", i%1000)
	case i%8009 == 41:
		return fmt.Sprintf("conn_timeout_ms = %d\n", i)
	case i%9001 == 43:
		return fmt.Sprintf("digest: %032x\n", uint64(i)*0x9e3779b97f4a7c15)
	case i%9007 == 47:
		return fmt.Sprintf("caf\u00e9 \u00c0\u00c9 na\u00efve %d\n", i)
	case i%9011 == 53:
		return fmt.Sprintf("order %012d\n", i)
	}
	return ""
}

// generate writes the files one at a time. BONITO_CORPUS names a folder to
// keep them in from one run to the next.
func generate(t testing.TB) (*onDisk, int64) {
	files, bytes := scaleSize(t)
	dir := os.Getenv("BONITO_CORPUS")
	if dir == "" {
		dir = t.TempDir()
	}
	dir = filepath.Join(dir, fmt.Sprintf("%d-%d", files, bytes))
	d := &onDisk{dir: dir}
	manifest := filepath.Join(dir, "manifest")
	var total int64
	if saved, err := os.ReadFile(manifest); err == nil {
		d.stored = make([]stored, len(saved)/binary.Size(stored{}))
		if _, err := binary.Decode(saved, binary.LittleEndian, d.stored); err != nil {
			t.Fatal(err)
		}
		for _, s := range d.stored {
			total += s.Size
		}
		return d, total
	}
	c := newCorpus()
	sizes := make([]float64, files)
	sum := 0.0
	for i := range sizes {
		sizes[i] = math.Exp(c.r.NormFloat64() * 1.1)
		sum += sizes[i]
	}
	for i := range files {
		size := max(64, int(sizes[i]/sum*float64(bytes)))
		var b strings.Builder
		b.Grow(size + 256)
		ext := c.r.IntN(5)
		at := c.r.IntN(size)
		put := planted(i)
		if c.r.IntN(50) == 0 {
			ext = 5
			data := make([]byte, size)
			for j := range data {
				data[j] = byte(c.r.Uint32())
			}
			data[0] = 0
			b.Write(data)
			put = ""
		}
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
		text := b.String() + put
		s := stored{N: int32(i), Rev: 1, Size: int64(len(text)), Group: int16(i % 1000), Ext: int8(ext)}
		hex.Decode(s.CID[:], []byte(cid(text)))
		if i%1000 == 0 {
			if err := os.MkdirAll(filepath.Dir(d.name(i)), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(d.name(i), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		d.stored = append(d.stored, s)
		total += s.Size
	}
	sortStored(d.stored)
	saved, err := binary.Append(nil, binary.LittleEndian, d.stored)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	return d, total
}

func sortStored(files []stored) {
	slices.SortFunc(files, func(a, b stored) int { return strings.Compare(a.entry().Path, b.entry().Path) })
}

type kind struct {
	name    string
	queries []api.GrepOptions
}

func kinds(c *corpus) []kind {
	// Words by how common they are.
	rare := func(i int) string { return c.words[3000+i*137] }
	mid := func(i int) string { return c.words[200+i*31] }
	top := []string{c.words[0], c.words[1], c.words[3], "return", "func", "err != nil", "string"}
	make7 := func(name string, f func(i int) api.GrepOptions) kind {
		k := kind{name: name}
		for i := range 7 {
			k.queries = append(k.queries, f(i))
		}
		return k
	}
	p := func(pattern string) api.GrepOptions { return api.GrepOptions{Pattern: pattern} }
	return []kind{
		make7("rare word", func(i int) api.GrepOptions {
			return p([]string{"zyzzyvaquartz", "conn_timeout_ms", "QXJZ", rare(1), rare(2), rare(3), rare(4)}[i])
		}),
		make7("common word", func(i int) api.GrepOptions { return p(top[i]) }),
		make7("no match", func(i int) api.GrepOptions {
			return p([]string{"xylophagous", "kkqqzz", "func zzzzq", "not here at all", mid(1) + "Q9", "0xdeadbeef", "@@@"}[i])
		}),
		make7("regex with literal", func(i int) api.GrepOptions {
			return p([]string{`conn_timeout_ms = \d+`, `zyzzy\w+ marker`, `func ` + mid(2) + `\w*\(`, rare(5) + `[._]\w+`, `QXJZ\d{3}\b`, `type \w+` + mid(3) + ` struct`, `return ` + mid(4) + `_\w+\[`}[i])
		}),
		make7("alternation", func(i int) api.GrepOptions {
			return p([]string{"zyzzyvaquartz|QXJZ", rare(6) + "|" + rare(7), "conn_timeout_ms|" + rare(8), "(" + mid(5) + "|" + mid(6) + ")Q", "xylophagous|kkqqzz", rare(9) + "|" + rare(10) + "|" + rare(11), "func (" + mid(7) + "|" + mid(8) + ")"}[i])
		}),
		make7("ignore case", func(i int) api.GrepOptions {
			return api.GrepOptions{Pattern: []string{"ZYZZYVAQUARTZ", "Conn_Timeout", "qxjz", rare(12), strings.ToUpper(rare(13)), "XYLOPHAGOUS", strings.ToUpper(mid(9))}[i], IgnoreCase: true}
		}),
		make7("date class", func(i int) api.GrepOptions {
			return p([]string{`\d{4}-\d{2}-\d{2}`, `\d{4}-\d\d-0\d`, `20\d\d-1[0-2]-\d\d`, `\b\d{4}-03-\d{2}`, `on \d{4}-\d`, `-\d{2}-\d{2} after`, `\d{2}-\d{2} after`}[i])
		}),
		make7("glob or folder", func(i int) api.GrepOptions {
			opt := p([]string{"zyzzyvaquartz", "return", rare(14), "xylophagous", mid(10), "conn_timeout_ms", c.words[2]}[i])
			if i%2 == 0 {
				opt.Glob = []string{"*.md", "p1*/**/*.go", "*.ts", "p03/**"}[i/2]
			} else {
				opt.Folder = []string{"p07", "p11/d03", "p02"}[i/2]
			}
			return opt
		}),
		make7("no literal", func(i int) api.GrepOptions {
			return p([]string{`[QX]{2}[JK][YZ]\d`, `[A-Z]{4}\d{3}`, `\d{9,}`, `[~^]{3}`, `^\s*[{(]\s*[)}]$`, `[À-ÿ]{2}`, `\b[0-9a-f]{32}\b`}[i])
		}),
	}
}

func quantile(d []time.Duration, q float64) time.Duration {
	slices.Sort(d)
	return d[min(len(d)-1, int(math.Ceil(q*float64(len(d))))-1)]
}

func ms(d time.Duration) string { return fmt.Sprintf("%.0f", float64(d.Microseconds())/1000) }

func heap() float64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return float64(m.HeapAlloc) / (1 << 20)
}

// TestScale measures a large drive. BONITO_PROFILE names a file for a CPU
// profile of the queries.
func TestScale(t *testing.T) {
	if os.Getenv("BONITO_SCALE") != "1" {
		t.Skip("set BONITO_SCALE=1")
	}
	start := time.Now()
	src, total := generate(t)
	files := len(src.stored)
	t.Logf("%d files, %d MiB, generated in %v", files, total>>20, time.Since(start).Round(time.Second))

	dir := t.TempDir()
	before := heap()
	x, err := search.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	src.x = x
	start = time.Now()
	x.Warm(src)
	x.Wait()
	built := time.Since(start)
	s := x.Stats()
	if s.LastError != nil {
		t.Fatal(s.LastError)
	}
	t.Logf("build %v (with merges): %d docs in %d segments, %d MiB on disk (%.1f%% of the text)",
		built.Round(100*time.Millisecond), s.Docs, s.Segments, s.Bytes>>20, 100*float64(s.Bytes)/float64(total))
	x.Close()
	x, src.x = nil, nil
	before = heap()
	start = time.Now()
	if x, err = search.Open(dir); err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	src.x = x
	opened, index := time.Since(start), heap()-before
	start = time.Now()
	if _, err := x.Listing(t.Context(), "drive", src); err != nil {
		t.Fatal(err)
	}
	listed, listing := time.Since(start), heap()-before-index
	perFile := func(mib float64) float64 { return mib * (1 << 20) / float64(files) }
	t.Logf("reopen %v, listing %v; heap index %.1f MiB (%.0f B/file), listing %.1f MiB (%.0f B/file)",
		opened.Round(time.Millisecond), listed.Round(time.Millisecond), index, perFile(index), listing, perFile(listing))
	x.Wait()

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

	// Every file is read once, so that the times are of the search and not of
	// what the system happened to have cached. The first pass is what a search of
	// everything costs when it has not.
	for range 2 {
		start = time.Now()
		var wg sync.WaitGroup
		for w := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var buf []byte
				for i := w; i < files; i += 8 {
					e := src.stored[i].entry()
					var err error
					if buf, err = src.Read(t.Context(), search.File{ID: e.ID, Size: e.Size}, buf); err != nil {
						t.Error(err)
						return
					}
				}
			}()
		}
		wg.Wait()
		t.Logf("reading every file: %v", time.Since(start).Round(time.Millisecond))
	}

	var table strings.Builder
	fmt.Fprintf(&table, "\n%-20s %7s %7s %7s %9s %9s %8s\n", "kind", "p50 ms", "p95 ms", "max ms", "matches", "reads", "pages>1")
	var all, onePage, selective []time.Duration
	under := 0
	for _, k := range kinds(newCorpus()) {
		var took []time.Duration
		matches, reads, partial := 0, int64(0), 0
		for _, opt := range k.queries {
			src.reads.Store(0)
			start := time.Now()
			found, pages := 0, 0
			// A whole answer: up to the limit, across pages that ran out of time.
			for {
				asked := time.Now()
				page, err := x.Grep(t.Context(), src, opt)
				onePage = append(onePage, time.Since(asked))
				if err != nil {
					t.Fatalf("%+v: %v", opt, err)
				}
				pages++
				found += len(page.Matches)
				if page.Complete || found >= 100 {
					break
				}
				opt.Cursor = page.Cursor
			}
			d := time.Since(start)
			took = append(took, d)
			matches += found
			if found < 100 {
				selective = append(selective, d)
			}
			reads += src.reads.Load()
			if pages > 1 {
				partial++
			}
			if d < 100*time.Millisecond {
				under++
			}
			if d > 200*time.Millisecond {
				t.Logf("slow: %q ignore case %v glob %q folder %q: %v, %d matches, %d reads", opt.Pattern, opt.IgnoreCase, opt.Glob, opt.Folder, d.Round(time.Millisecond), found, src.reads.Load())
			}
		}
		all = append(all, took...)
		fmt.Fprintf(&table, "%-20s %7s %7s %7s %9d %9d %8d\n", k.name, ms(quantile(took, .5)), ms(quantile(took, .95)), ms(quantile(took, 1)), matches/len(k.queries), reads/int64(len(k.queries)), partial)
	}
	fmt.Fprintf(&table, "%-20s %7s %7s %7s   %d of %d under 100 ms\n", "all", ms(quantile(all, .5)), ms(quantile(all, .95)), ms(quantile(all, 1)), under, len(all))
	fmt.Fprintf(&table, "%-20s %7s %7s %7s   %d pages\n", "one page", ms(quantile(onePage, .5)), ms(quantile(onePage, .95)), ms(quantile(onePage, 1)), len(onePage))
	fmt.Fprintf(&table, "%-20s %7s %7s %7s   %d answers of under 100 matches\n", "selective", ms(quantile(selective, .5)), ms(quantile(selective, .95)), ms(quantile(selective, 1)), len(selective))
	t.Log(table.String())

	// One file is saved, and searched for at once.
	var took, followed []time.Duration
	for i := range 9 {
		s := &src.stored[(i*7919+13)%len(src.stored)]
		text := fmt.Sprintf("freshlysaved%dword\n", i)
		s.Rev, s.Size = s.Rev+1, int64(len(text))
		hex.Decode(s.CID[:], []byte(cid(text)))
		if src.newer == nil {
			src.newer = map[int]string{}
		}
		src.newer[int(s.N)] = text
		src.changes = append(src.changes, api.Change{Seq: int64(2 + len(src.changes)), Kind: api.OpPut, Entry: s.entry()})
		start := time.Now()
		if i%2 == 0 {
			if _, err := x.Listing(t.Context(), "drive", src); err != nil {
				t.Fatal(err)
			}
			followed = append(followed, time.Since(start))
		}
		page, err := x.Grep(t.Context(), src, api.GrepOptions{Pattern: fmt.Sprintf("freshlysaved%dword", i)})
		for err == nil && !page.Complete && len(page.Matches) == 0 {
			page, err = x.Grep(t.Context(), src, api.GrepOptions{Pattern: fmt.Sprintf("freshlysaved%dword", i), Cursor: page.Cursor})
		}
		took = append(took, time.Since(start))
		if err != nil || len(page.Matches) != 1 {
			t.Fatalf("the saved file: %+v %v", page, err)
		}
	}
	t.Logf("after one commit: listing p50 %s max %s ms; search p50 %s max %s ms",
		ms(quantile(followed, .5)), ms(quantile(followed, 1)), ms(quantile(took, .5)), ms(quantile(took, 1)))
}
