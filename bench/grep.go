//go:build unix

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/test/harness"
)

// corpusVersion changes when the generator does, so old copies are not reused.
const corpusVersion = 2

// corpus describes generated text on disk and what a search must find in it.
type corpus struct {
	dir     string
	Files   int   `json:"files"`
	Bytes   int64 `json:"bytes"`
	Queries []struct {
		Name       string `json:"name"`
		Pattern    string `json:"pattern"`
		IgnoreCase bool   `json:"ignore_case"`
		Matches    int    `json:"matches"`
	} `json:"queries"`
}

func corpusPath(i int) string { return fmt.Sprintf("d%02d/s%02d/f%06d.txt", i%20, i%37, i) }

// The needles are upper case or hold a digit, and the words are lower case
// letters only, so nothing matches by chance.
const (
	rare     = "NEEDLE_rare_7f3a"
	frequent = "call_handler_"
	mixed    = "MixedCase_Marker9"
)

// fileText is file i of a corpus, the same for the same seed.
func fileText(seed uint64, i, size int, words []string) []byte {
	r := rand.New(rand.NewPCG(seed, uint64(i)))
	var b strings.Builder
	b.Grow(size + 200)
	plant := func() {
		if i%1000 == 7 {
			fmt.Fprintf(&b, "here is %s once\n", rare)
		}
		if i%50 == 3 {
			fmt.Fprintf(&b, "x = %s%03d(y)\n", frequent, i%1000)
		}
		if i%500 == 11 {
			b.WriteString(mixed + " appears\n")
		}
	}
	line, planted := 0, false
	for b.Len() < size {
		word := words[r.IntN(len(words))]
		b.WriteString(word)
		line += len(word) + 1
		if line < 70 {
			b.WriteByte(' ')
			continue
		}
		b.WriteByte('\n')
		line = 0
		if !planted && b.Len() > size/2 {
			plant()
			planted = true
		}
	}
	b.WriteByte('\n')
	if !planted {
		plant()
	}
	return []byte(b.String())
}

func vocabulary(seed uint64) []string {
	r := rand.New(rand.NewPCG(seed, 1<<63))
	words := make([]string, 5000)
	for i := range words {
		word := make([]byte, 2+r.IntN(9))
		for j := range word {
			word[j] = byte('a' + r.IntN(26))
		}
		words[i] = string(word)
	}
	return words
}

// generate makes a corpus under root, or returns the one already there. It
// builds beside its final place and renames, so two runs cannot mix.
func generate(root string, seed uint64, files int, total int64) (*corpus, error) {
	dir := filepath.Join(root, fmt.Sprintf("v%d-seed%d-files%d-bytes%d", corpusVersion, seed, files, total))
	load := func() (*corpus, error) {
		data, err := os.ReadFile(filepath.Join(dir, "corpus.json"))
		if err != nil {
			return nil, err
		}
		c := &corpus{dir: dir}
		return c, json.Unmarshal(data, c)
	}
	if c, err := load(); err == nil {
		return c, nil
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	building, err := os.MkdirTemp(root, "building-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(building)
	words, size := vocabulary(seed), int(total/int64(files))
	var written int64
	var rares, frequents, mixeds int
	for i := range files {
		data := fileText(seed, i, size, words)
		path := filepath.Join(building, "files", filepath.FromSlash(corpusPath(i)))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			return nil, err
		}
		written += int64(len(data))
		if i%1000 == 7 {
			rares++
		}
		if i%50 == 3 {
			frequents++
		}
		if i%500 == 11 {
			mixeds++
		}
	}
	manifest, err := json.Marshal(map[string]any{"files": files, "bytes": written, "queries": []map[string]any{
		{"name": "rare", "pattern": rare, "matches": rares},
		{"name": "frequent", "pattern": frequent, "matches": frequents},
		{"name": "absent", "pattern": "NOTHING_has_this_0", "matches": 0},
		{"name": "regex", "pattern": frequent + `[0-9]{3}\(`, "matches": frequents},
		{"name": "nocase", "pattern": strings.ToLower(mixed), "ignore_case": true, "matches": mixeds},
	}})
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(building, "corpus.json"), manifest, 0o644); err != nil {
		return nil, err
	}
	if err := os.Rename(building, dir); err != nil {
		if c, loaded := load(); loaded == nil {
			return c, nil
		}
		return nil, err
	}
	return load()
}

// search runs one search through all its pages. It returns the matches found,
// when the first page came and when the last one did.
func search(ctx context.Context, d api.Drive, options api.GrepOptions) (found int, first, whole time.Duration, err error) {
	began := time.Now()
	for {
		page, err := d.Grep(ctx, options)
		if err != nil {
			return 0, 0, 0, err
		}
		if first == 0 {
			first = time.Since(began)
		}
		found += len(page.Matches)
		if page.Skipped > 0 {
			return 0, 0, 0, fmt.Errorf("%d files were skipped", page.Skipped)
		}
		if page.Cursor == "" {
			if !page.Complete {
				return 0, 0, 0, errors.New("the search ended incomplete")
			}
			return found, first, time.Since(began), nil
		}
		options.Cursor = page.Cursor
	}
}

// justSaved commits a new token and searches for it at once: an acknowledged
// commit must be found by the next search.
func justSaved(ctx context.Context, d api.Drive, path string) (time.Duration, error) {
	token := "TOKEN_" + strings.ReplaceAll(path, "/", "_") + "_9"
	if _, err := save(ctx, d, path, 0, []byte("a line with "+token+"\n")); err != nil {
		return 0, err
	}
	found, _, whole, err := search(ctx, d, api.GrepOptions{Pattern: token})
	if err == nil && found != 1 {
		err = fmt.Errorf("a search right after the commit of %s found %d matches, want 1", path, found)
	}
	return whole, err
}

// writing commits perSecond small files, each when it is due, until ctx ends.
// The files hold no needle, so the counts of the queries stay right.
func writing(ctx context.Context, d api.Drive, perSecond int, words []string) (stop func() (int, error)) {
	ctx, cancel := context.WithCancel(ctx)
	var (
		wg      sync.WaitGroup
		done    atomic.Int64
		failure atomic.Value
	)
	wg.Go(func() {
		start := time.Now()
		for i := 0; ; i++ {
			select {
			case <-time.After(time.Until(start.Add(time.Duration(i) * time.Second / time.Duration(perSecond)))):
			case <-ctx.Done():
				return
			}
			wg.Go(func() {
				var b strings.Builder
				for j := range 200 {
					b.WriteString(words[(i*7+j)%len(words)] + " ")
				}
				if _, err := save(context.WithoutCancel(ctx), d, fmt.Sprintf("live/f%06d.txt", i), 0, []byte(b.String())); err != nil {
					failure.Store(err)
					return
				}
				done.Add(1)
			})
		}
	})
	return func() (int, error) {
		cancel()
		wg.Wait()
		err, _ := failure.Load().(error)
		return int(done.Load()), err
	}
}

// restarts measures what a restarted server costs the first searches: once
// with no index yet, and then with what it left on disk.
func restarts(e *env, r *Result, s *harness.Server, d drive, c *corpus, rounds int) error {
	absent := api.GrepOptions{Pattern: "NOTHING_has_this_0"}
	first := func() (time.Duration, api.Drive, error) {
		if _, err := restart(e.ctx, s); err != nil {
			return 0, nil, err
		}
		client, err := d.open(e.ctx)
		if err != nil {
			return 0, nil, err
		}
		_, _, took, err := search(e.ctx, client, absent)
		return took, client, err
	}
	began := time.Now()
	took, _, err := first()
	if err != nil {
		return err
	}
	r.Metrics["first_search"] = milliseconds([]time.Duration{took})
	busyUntil, peak, err := settle(e.ctx, s)
	if err != nil {
		return err
	}
	r.Metrics["rss_building"] = amount("MiB", peak, 1)
	r.Metrics["rss_after_index"] = amount("MiB", rss(s.PID()), 1)
	// A server without an index writes none, and has no build to time.
	if size := folderSize(filepath.Join(s.Data, "index")); size > 0 {
		r.Metrics["index_build"] = amount("s", busyUntil.Sub(began).Seconds(), 1)
		r.Metrics["index_disk"] = info("MiB", float64(size)/(1<<20))
	}
	var again []time.Duration
	for range rounds {
		took, _, err := first()
		if err != nil {
			return err
		}
		again = append(again, took)
		if _, _, err := settle(e.ctx, s); err != nil {
			return err
		}
	}
	r.Metrics["first_after_restart"] = milliseconds(again)
	return nil
}

// grep times whole searches, all pages, and checks what they find: on a quiet
// drive, then while commits arrive.
func grep(e *env, r *Result) error {
	files := e.size(100_000, 5000, 1000, 200)
	total := int64(e.size(1<<30, 50<<20, 10<<20, 2<<20))
	rounds := e.size(20, 10, 5, 3)
	// The memory target scans its whole history for each read, so more writes than
	// a slow machine can take in would keep the searches from ever ending.
	perSecond := e.size(20, 20, 5, 2)
	r.Params["files"], r.Params["bytes"], r.Params["seed"], r.Params["corpus_version"] = files, total, e.seed, corpusVersion
	r.Params["rounds"], r.Params["writes_per_s"] = rounds, perSecond
	// A shared /tmp may also hold a corpus from a run as root.
	root := filepath.Join(os.TempDir(), fmt.Sprintf("bonito-bench-corpus-%d", os.Geteuid()))
	c, err := generate(root, e.seed, files, total)
	if err != nil {
		return err
	}
	d, err := e.drive()
	if err != nil {
		return err
	}
	client, err := d.open(e.ctx)
	if err != nil {
		return err
	}
	i := 0
	err = fill(e.ctx, client, func() (string, []byte, bool, error) {
		if i == c.Files {
			return "", nil, false, nil
		}
		path := corpusPath(i)
		i++
		data, err := os.ReadFile(filepath.Join(c.dir, "files", filepath.FromSlash(path)))
		return path, data, true, err
	})
	if err != nil {
		return err
	}
	if s := serverOf(d); s != nil {
		if err := restarts(e, r, s, d, c, e.size(5, 3, 1, 1)); err != nil {
			return err
		}
		if client, err = d.open(e.ctx); err != nil {
			return err
		}
	}
	// One of each before the clock starts.
	for _, q := range c.Queries {
		if _, _, _, err := search(e.ctx, client, api.GrepOptions{Pattern: q.Pattern, IgnoreCase: q.IgnoreCase}); err != nil {
			return fmt.Errorf("%s: %w", q.Name, err)
		}
	}
	saved := 0
	phase := func(suffix string) error {
		var after []time.Duration
		for _, q := range c.Queries {
			var first, whole []time.Duration
			for range rounds {
				options := api.GrepOptions{Pattern: q.Pattern, IgnoreCase: q.IgnoreCase}
				found, one, all, err := search(e.ctx, client, options)
				if err != nil {
					return fmt.Errorf("%s%s: %w", q.Name, suffix, err)
				}
				if found != q.Matches {
					return fmt.Errorf("%s%s: found %d matches, want %d", q.Name, suffix, found, q.Matches)
				}
				first, whole = append(first, one), append(whole, all)
			}
			r.Metrics[q.Name+suffix] = milliseconds(whole)
			r.Metrics[q.Name+suffix+"_page1"] = milliseconds(first)
		}
		for range max(rounds, 20) {
			saved++
			took, err := justSaved(e.ctx, client, fmt.Sprintf("saved/f%d.txt", saved))
			if err != nil {
				return err
			}
			after = append(after, took)
		}
		r.Metrics["after_commit"+suffix] = milliseconds(after)
		return nil
	}
	used := usage(d, r)
	if err := phase(""); err != nil {
		return err
	}
	used()
	writer, err := d.open(e.ctx)
	if err != nil {
		return err
	}
	began := time.Now()
	stop := writing(e.ctx, writer, perSecond, vocabulary(e.seed))
	err = phase("_writing")
	elapsed := time.Since(began)
	written, writeErr := stop()
	if err := cmp.Or(err, writeErr); err != nil {
		return err
	}
	r.Metrics["writes"] = info("ops/s", float64(written)/elapsed.Seconds())
	return nil
}
