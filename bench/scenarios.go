//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

type scenario struct {
	name string
	run  func(*env, *Result) error
}

var scenarios = func() []scenario {
	var all []scenario
	for _, size := range []struct {
		name  string
		bytes int
	}{{"1k", 1 << 10}, {"1m", 1 << 20}} {
		for _, writers := range []int{1, 8, 64} {
			all = append(all, scenario{fmt.Sprintf("commit-%s-w%d", size.name, writers), commits(size.bytes, writers)})
		}
	}
	all = append(all, scenario{"commit-batch", batch})
	return append(all, scenario{"watch", watch(1 << 10)}, scenario{"watch-1m", watch(1 << 20)}, scenario{"fanout", fanout}, scenario{"list", list}, scenario{"range", ranges}, scenario{"grep", grep})
}()

// env is what one scenario runs with.
type env struct {
	ctx     context.Context
	target  target
	quick   bool
	mem     bool // Mem is slow on purpose, so sizes shrink
	seed    uint64
	streams int
	drives  []drive
}

// size picks by target and length of run.
func (e *env) size(full, quick, mem, memQuick int) int {
	switch {
	case e.mem && e.quick:
		return memQuick
	case e.mem:
		return mem
	case e.quick:
		return quick
	}
	return full
}

func (e *env) drive() (drive, error) {
	d, err := e.target.newDrive(e.ctx)
	if err == nil {
		e.drives = append(e.drives, d)
	}
	return d, err
}

func (e *env) done() {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(e.ctx), time.Minute)
	defer cancel()
	for _, d := range e.drives {
		d.remove(ctx)
	}
}

// random is incompressible data that is the same for the same seed.
func random(seed uint64, n int) []byte {
	var key [32]byte
	binary.LittleEndian.PutUint64(key[:], seed)
	data := make([]byte, n)
	rand.NewChaCha8(key).Read(data)
	return data
}

// save uploads data and commits it to path on top of base, and returns the
// commit's result.
func save(ctx context.Context, d api.Drive, path string, base int64, data []byte) (api.CommitResult, error) {
	content, err := api.Upload(ctx, d, bytes.NewReader(data))
	if err != nil {
		return api.CommitResult{}, err
	}
	return d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: path, Base: base, Content: content}}})
}

// commits measures how long a save takes, with each writer rewriting its own
// file through its own client.
func commits(size, writers int) func(*env, *Result) error {
	return func(e *env, r *Result) error {
		// Enough that a run lasts seconds: two seconds of commits swing by half.
		total, limit := e.size(20_000, 300, 200, 64), time.Duration(e.size(20, 5, 10, 3))*time.Second
		if size > api.MaxInline {
			total = e.size(500, 100, 64, 64)
		}
		r.Params["bytes"], r.Params["writers"], r.Params["max_commits"], r.Params["max_seconds"] = size, writers, total, limit.Seconds()
		d, err := e.drive()
		if err != nil {
			return err
		}
		ctx, cancel := context.WithCancel(e.ctx)
		defer cancel()
		var (
			wg      sync.WaitGroup
			mu      sync.Mutex
			samples []time.Duration
			failure error
			next    atomic.Int64
		)
		clients := make([]api.Drive, writers)
		for i := range clients {
			if clients[i], err = d.open(ctx); err != nil {
				return err
			}
		}
		// One save each before the clock starts: connections and first use of
		// the database are not what is measured.
		bases := make([]int64, writers)
		for w, client := range clients {
			result, err := save(ctx, client, "w"+strconv.Itoa(w), 0, random(e.seed+uint64(w), size))
			if err != nil {
				return err
			}
			bases[w] = result.Results[0].Entry.Rev
		}
		used := usage(d, r)
		start := time.Now()
		for w, client := range clients {
			wg.Go(func() {
				data := random(e.seed+uint64(w), size)
				path, base := "w"+strconv.Itoa(w), bases[w]
				for time.Since(start) < limit {
					n := next.Add(1)
					if n > int64(total) {
						return
					}
					// New content each time, or the blocks would already be there.
					binary.LittleEndian.PutUint64(data, uint64(n))
					began := time.Now()
					result, err := save(ctx, client, path, base, data)
					took := time.Since(began)
					mu.Lock()
					if err != nil {
						if failure == nil {
							failure = err
						}
						mu.Unlock()
						cancel()
						return
					}
					samples = append(samples, took)
					mu.Unlock()
					base = result.Results[0].Entry.Rev
				}
			})
		}
		wg.Wait()
		elapsed := time.Since(start)
		used()
		if failure != nil {
			return failure
		}
		r.Metrics["commit"] = milliseconds(samples)
		r.Metrics["commits"] = rate("ops/s", float64(len(samples))/elapsed.Seconds(), len(samples))
		return e.ctx.Err()
	}
}

// batch measures one commit that makes as many files as a commit may.
func batch(e *env, r *Result) error {
	files, n := e.size(api.MaxOps, api.MaxOps, 100, 50), e.size(60, 5, 3, 2)
	r.Params["files_per_commit"], r.Params["bytes"], r.Params["commits"] = files, 1<<10, n
	d, err := e.drive()
	if err != nil {
		return err
	}
	client, err := d.open(e.ctx)
	if err != nil {
		return err
	}
	data := random(e.seed, 1<<10)
	var samples []time.Duration
	for i := range n + 1 {
		ops := make([]api.Op, files)
		for j := range ops {
			mine := bytes.Clone(data)
			binary.LittleEndian.PutUint64(mine, uint64(i*files+j))
			ops[j] = api.Op{Kind: api.OpPut, Path: fmt.Sprintf("b%03d/f%04d", i, j), Content: &api.Content{Size: int64(len(mine)), Inline: mine}}
		}
		began := time.Now()
		if _, err := client.Commit(e.ctx, api.CommitRequest{Key: api.NewKey(), Ops: ops}); err != nil {
			return err
		}
		if i > 0 { // the first warms up
			samples = append(samples, time.Since(began))
		}
	}
	r.Metrics["commit"] = milliseconds(samples)
	return nil
}

// arrival is what another client saw: when Watch told it of seq, and when it
// held the bytes of what changed.
type arrival struct {
	seq         int64
	told, held  time.Time
	fileContent []byte
}

// follow is that other client. It reads every file a change names, as a mirror
// of the drive would.
func follow(ctx context.Context, d api.Drive, seqs <-chan int64, out chan<- arrival) error {
	var after int64
	for seq := range seqs {
		a := arrival{seq: seq, told: time.Now()}
		for after < seq {
			page, err := d.Changes(ctx, after, api.MaxPage)
			if err != nil {
				return err
			}
			for _, c := range page.Changes {
				reader, err := api.OpenFile(ctx, d, c.Entry.ID, c.Entry.Rev)
				if err != nil {
					return err
				}
				if a.fileContent, err = io.ReadAll(reader); err != nil {
					return err
				}
			}
			if page.Next <= after {
				break
			}
			after = page.Next
		}
		a.held = time.Now()
		select {
		case out <- a:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return errors.New("the watch stream closed")
}

// watch measures from the start of a save by one client until another is told
// of it by Watch, and until that other one has read the new bytes. Both times
// are taken as they happen, whether or not the writer has its reply yet.
func watch(size int) func(*env, *Result) error {
	return func(e *env, r *Result) error {
		n := e.size(500, 100, 100, 30)
		if size > api.MaxInline {
			n = e.size(600, 50, 30, 10)
		}
		const warm = 5
		r.Params["commits"], r.Params["bytes"] = n, size
		d, err := e.drive()
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(e.ctx, 5*time.Minute)
		defer cancel()
		writer, err := d.open(ctx)
		if err != nil {
			return err
		}
		other, err := d.open(ctx)
		if err != nil {
			return err
		}
		seqs, err := other.Watch(ctx, 0)
		if err != nil {
			return err
		}
		arrivals := make(chan arrival, n+warm)
		failed := make(chan error, 1)
		var reading sync.WaitGroup
		reading.Go(func() { failed <- follow(ctx, other, seqs, arrivals) })
		defer reading.Wait()
		defer cancel()
		data := random(e.seed, size)
		var base int64
		var told, held []time.Duration
		for i := range n + warm {
			binary.LittleEndian.PutUint64(data, uint64(i))
			began := time.Now()
			result, err := save(ctx, writer, "f", base, data)
			if err != nil {
				return err
			}
			base = result.Results[0].Entry.Rev
			var a arrival
			for a.seq < result.Seq {
				select {
				case a = <-arrivals:
				case err := <-failed:
					failed <- err
					return fmt.Errorf("the other client: %w", err)
				case <-time.After(10 * time.Second):
					return fmt.Errorf("commit %d was not announced within 10s", result.Seq)
				}
			}
			if !bytes.Equal(a.fileContent, data) {
				return fmt.Errorf("after commit %d the other client read other bytes", result.Seq)
			}
			if i >= warm {
				told = append(told, a.told.Sub(began))
				held = append(held, a.held.Sub(began))
			}
		}
		r.Metrics["save_to_watch"] = milliseconds(told)
		r.Metrics["save_to_read"] = milliseconds(held)
		return nil
	}
}

type receipt struct {
	seq int64
	at  time.Time
}

// firstAt is when a stream first learned of seq or of something later, which
// is how Watch announces it: it skips to the newest.
func firstAt(receipts []receipt, seq int64) (time.Time, bool) {
	i := sort.Search(len(receipts), func(i int) bool { return receipts[i].seq >= seq })
	if i == len(receipts) {
		return time.Time{}, false
	}
	return receipts[i].at, true
}

// fanout keeps many watch streams open while writing at a fixed rate. Latency
// counts from when a write was due, so a stall is not hidden by writing less.
func fanout(e *env, r *Result) error {
	streams := e.streams
	if streams == 0 {
		streams = e.size(1000, 1000, 100, 100)
	}
	perSecond, seconds := 100, e.size(15, 5, 3, 2)
	total := perSecond * seconds
	r.Params["streams"], r.Params["writes_per_s"], r.Params["seconds"] = streams, perSecond, seconds
	d, err := e.drive()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(e.ctx, time.Duration(seconds)*time.Second+3*time.Minute)
	defer cancel()
	watching, stop := context.WithCancel(ctx)
	defer stop()
	var (
		wg      sync.WaitGroup
		closed  atomic.Int64
		caught  atomic.Int64
		last    atomic.Int64 // seq of the final commit, once known
		got     = make([][]receipt, streams)
		allDone = make(chan struct{})
		once    sync.Once
	)
	finish := func() {
		if caught.Add(1) == int64(streams) {
			once.Do(func() { close(allDone) })
		}
	}
	defer wg.Wait()
	defer stop()
	for i := range streams {
		client, err := d.open(ctx)
		if err != nil {
			return fmt.Errorf("client %d: %w", i, err)
		}
		seqs, err := client.Watch(watching, 0)
		if err != nil {
			return fmt.Errorf("stream %d: %w", i, err)
		}
		wg.Go(func() {
			finished := false
			for seq := range seqs {
				got[i] = append(got[i], receipt{seq, time.Now()})
				if end := last.Load(); !finished && end > 0 && seq >= end {
					finished = true
					finish()
				}
			}
			if watching.Err() == nil {
				closed.Add(1)
			}
		})
	}
	writer, err := d.open(ctx)
	if err != nil {
		return err
	}
	type done struct {
		seq       int64
		due       time.Time
		latency   time.Duration
		completed bool
	}
	written := make([]done, total)
	var writes sync.WaitGroup
	var failed atomic.Value
	data := random(e.seed, 1<<10)
	// A second of writes at the same rate before the clock starts.
	for i := range perSecond {
		mine := bytes.Clone(data)
		binary.LittleEndian.PutUint64(mine, uint64(i))
		writes.Go(func() {
			if _, err := save(ctx, writer, "warm"+strconv.Itoa(i), 0, mine); err != nil {
				failed.Store(err.Error())
			}
		})
		select {
		case <-time.After(time.Second / time.Duration(perSecond)):
		case <-ctx.Done():
			writes.Wait()
			return ctx.Err()
		}
	}
	writes.Wait()
	used := usage(d, r)
	sampling, stopMemory := context.WithCancel(ctx)
	defer stopMemory()
	peak := make(chan float64, 1)
	go func() {
		most := 0.0
		for s := serverOf(d); s != nil; {
			most = max(most, rss(s.PID()))
			select {
			case <-sampling.Done():
				peak <- most
				return
			case <-time.After(time.Second):
			}
		}
		peak <- most
	}()
	start := time.Now()
writing:
	for i := range total {
		due := start.Add(time.Duration(i) * time.Second / time.Duration(perSecond))
		select {
		case <-time.After(time.Until(due)):
		case <-ctx.Done():
			// Join the writes and stop the memory sampler before drive cleanup.
			break writing
		}
		mine := bytes.Clone(data)
		binary.LittleEndian.PutUint64(mine, uint64(i))
		writes.Go(func() {
			result, err := save(ctx, writer, "f"+strconv.Itoa(i), 0, mine)
			if err != nil {
				failed.Store(err.Error())
				return
			}
			written[i] = done{result.Seq, due, time.Since(due), true}
		})
	}
	writes.Wait()
	elapsed := time.Since(start)
	// None is opened again, so those open now were open together all along.
	r.Metrics["open"] = info("streams", float64(int64(streams)-closed.Load()))
	used()
	stopMemory()
	if most := <-peak; most > 0 {
		r.Metrics["server_rss"] = amount("MiB", most, 1)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if message, ok := failed.Load().(string); ok {
		return errors.New(message)
	}
	var end int64
	for _, w := range written {
		end = max(end, w.seq)
	}
	last.Store(end)
	// One more commit, so that a stream that saw the end before it was known
	// still has something to receive.
	if _, err := save(ctx, writer, "end", 0, data); err != nil {
		return err
	}
	select {
	case <-allDone:
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(30 * time.Second):
	}
	stop()
	wg.Wait()
	var commit, delivery []time.Duration
	missed := 0
	for _, w := range written {
		commit = append(commit, w.latency)
		for _, receipts := range got {
			at, ok := firstAt(receipts, w.seq)
			if !ok {
				missed++
				continue
			}
			delivery = append(delivery, at.Sub(w.due))
		}
	}
	r.Metrics["commit"] = milliseconds(commit)
	r.Metrics["delivery"] = milliseconds(delivery)
	r.Metrics["commits"] = rate("ops/s", float64(total)/elapsed.Seconds(), total)
	if missed > 0 || closed.Load() > 0 {
		return fmt.Errorf("%d deliveries never arrived and %d streams closed", missed, closed.Load())
	}
	return nil
}

// fill commits many small files. next returns ok false when there are no more.
func fill(ctx context.Context, d api.Drive, next func() (path string, data []byte, ok bool, err error)) error {
	var ops []api.Op
	size := 0
	flush := func() error {
		if len(ops) == 0 {
			return nil
		}
		_, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: ops})
		ops, size = nil, 0
		return err
	}
	for {
		path, data, ok, err := next()
		if err != nil {
			return err
		}
		if !ok {
			return flush()
		}
		if len(ops) == api.MaxOps || size+len(data) > api.BlockSize {
			if err := flush(); err != nil {
				return err
			}
		}
		ops = append(ops, api.Op{Kind: api.OpPut, Path: path, Content: &api.Content{Size: int64(len(data)), Inline: data}})
		size += len(data)
	}
}

// list pages through a large drive.
func list(e *env, r *Result) error {
	files, rounds := e.size(100_000, 10_000, 2000, 500), e.size(3, 3, 3, 2)
	r.Params["files"], r.Params["page"] = files, api.MaxPage
	d, err := e.drive()
	if err != nil {
		return err
	}
	client, err := d.open(e.ctx)
	if err != nil {
		return err
	}
	s := serverOf(d)
	if s != nil {
		if _, _, err := settle(e.ctx, s); err != nil {
			return err
		}
		r.Metrics["rss_before"] = amount("MiB", rss(s.PID()), 1)
	}
	i := 0
	err = fill(e.ctx, client, func() (string, []byte, bool, error) {
		if i == files {
			return "", nil, false, nil
		}
		i++
		return fmt.Sprintf("dir%03d/file%06d.txt", i%100, i), []byte(strconv.Itoa(i)), true, nil
	})
	if err != nil {
		return err
	}
	want := files + min(files, 100)
	var pages, whole []time.Duration
	for range rounds {
		options := api.ListOptions{Recursive: true}
		count, began := 0, time.Now()
		for {
			at := time.Now()
			page, err := client.List(e.ctx, options)
			if err != nil {
				return err
			}
			pages = append(pages, time.Since(at))
			count += len(page.Entries)
			if page.Cursor == "" {
				break
			}
			options.Cursor = page.Cursor
		}
		whole = append(whole, time.Since(began))
		if count != want {
			return fmt.Errorf("listed %d entries, want %d", count, want)
		}
	}
	r.Metrics["page"] = milliseconds(pages)
	r.Metrics["whole"] = milliseconds(whole)
	if s == nil {
		return nil
	}
	r.Metrics["rss_listed"] = amount("MiB", rss(s.PID()), 1)
	var starts []time.Duration
	for range 5 {
		took, err := restart(e.ctx, s)
		if err != nil {
			return err
		}
		starts = append(starts, took)
	}
	r.Metrics["start"] = milliseconds(starts)
	if _, _, err := settle(e.ctx, s); err != nil {
		return err
	}
	r.Metrics["rss_rest"] = amount("MiB", rss(s.PID()), 1)
	return nil
}

// counted adds up what a client is given to read.
type counted struct {
	api.Drive
	bytes *atomic.Int64
	first *time.Time
}

func (c counted) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	m, err := c.Drive.Manifest(ctx, id, rev)
	if err == nil {
		encoded, _ := json.Marshal(m)
		c.bytes.Add(int64(len(encoded)))
	}
	return m, err
}

func (c counted) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	body, err := c.Drive.ReadBlock(ctx, hash, offset, length)
	if err != nil {
		return nil, err
	}
	return &countingReader{body, c.bytes, c.first}, nil
}

type countingReader struct {
	io.ReadCloser
	bytes *atomic.Int64
	first *time.Time // when the first byte of the file came, if wanted
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	if n > 0 && c.first != nil && c.first.IsZero() {
		*c.first = time.Now()
	}
	c.bytes.Add(int64(n))
	return n, err
}

// bigFile commits a file of blocks blocks. Only those around the middle are
// distinct; the rest repeat one block, so that 10 GiB costs a few uploads.
func bigFile(ctx context.Context, d api.Drive, seed uint64, blocks int) (api.Entry, [][]byte, int, error) {
	distinct := min(8, blocks)
	first := (blocks - distinct) / 2
	content := &api.Content{Size: int64(blocks) * api.BlockSize}
	var kept [][]byte
	put := func(data []byte) (string, error) {
		hash := api.HashBlock(data)
		return hash, d.PutBlock(ctx, hash, data)
	}
	filler, err := put(random(seed, api.BlockSize))
	if err != nil {
		return api.Entry{}, nil, 0, err
	}
	for i := range blocks {
		hash := filler
		if i >= first && i < first+distinct {
			data := random(seed+uint64(i)+1, api.BlockSize)
			if hash, err = put(data); err != nil {
				return api.Entry{}, nil, 0, err
			}
			kept = append(kept, data)
		}
		content.Blocks = append(content.Blocks, hash)
	}
	result, err := d.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "big.bin", Content: content}}})
	if err != nil {
		return api.Entry{}, nil, 0, err
	}
	return result.Results[0].Entry, kept, first, nil
}

// straddle is an offset whose read of length needs two blocks, which costs most.
func straddle(block int, length int) int64 {
	return int64(block+1)*api.BlockSize - int64(length)/2
}

// ranges reads 1 MiB from the middle of a big file: first by a client that has
// read nothing, then again on the same handle. Cold is the client's side only:
// the server has just written the file, so the disk cache holds it.
func ranges(e *env, r *Result) error {
	const length = 1 << 20
	blocks := e.size(2560, 256, 16, 8)
	n := e.size(50, 20, 20, 8)
	r.Params["file_bytes"], r.Params["read_bytes"], r.Params["distinct_blocks"] = int64(blocks)*api.BlockSize, length, min(8, blocks)
	d, err := e.drive()
	if err != nil {
		return err
	}
	writer, err := d.open(e.ctx)
	if err != nil {
		return err
	}
	entry, kept, first, err := bigFile(e.ctx, writer, e.seed, blocks)
	if err != nil {
		return err
	}
	pick := rand.New(rand.NewPCG(e.seed, 1))
	var cold, warm, firstByte []time.Duration
	var coldBytes, warmBytes []float64
	p := make([]byte, length)
	for range n {
		offset := int64(first)*api.BlockSize + pick.Int64N(int64(len(kept))*api.BlockSize-length)
		client, err := d.open(e.ctx)
		if err != nil {
			return err
		}
		fetched := new(atomic.Int64)
		first0 := new(time.Time)
		began := time.Now()
		reader, err := api.OpenFile(e.ctx, counted{client, fetched, first0}, entry.ID, 0)
		if err != nil {
			return err
		}
		if _, err := reader.ReadAt(p, offset); err != nil {
			return err
		}
		cold = append(cold, time.Since(began))
		firstByte = append(firstByte, first0.Sub(began))
		coldBytes = append(coldBytes, float64(fetched.Swap(0)))
		at := offset - int64(first)*api.BlockSize
		i, from := at/api.BlockSize, at%api.BlockSize
		want := slices.Clone(kept[i][from:min(from+length, api.BlockSize)])
		if len(want) < length {
			want = append(want, kept[i+1][:length-len(want)]...)
		}
		if !bytes.Equal(p, want) {
			return fmt.Errorf("a read at %d returned other bytes", offset)
		}
		began = time.Now()
		if _, err := reader.ReadAt(p, offset); err != nil {
			return err
		}
		warm = append(warm, time.Since(began))
		warmBytes = append(warmBytes, float64(fetched.Load()))
	}
	r.Metrics["cold"] = milliseconds(cold)
	r.Metrics["first_byte"] = milliseconds(firstByte)
	r.Metrics["warm"] = milliseconds(warm)
	r.Metrics["cold_fetched"] = amount("bytes", slices.Max(coldBytes), n)
	r.Metrics["warm_fetched"] = amount("bytes", slices.Max(warmBytes), n)
	at := straddle(first, length)
	if len(kept) < 2 {
		at = int64(first) * api.BlockSize
	}
	return wire(e, r, d, entry.ID, at, p)
}

// wire reads once more through a proxy, so that bytes are counted on the
// network, headers and anything read ahead included.
func wire(e *env, r *Result, d drive, id string, offset int64, p []byte) error {
	w, ok := d.(interface {
		openWire(context.Context) (api.Drive, func() int64, func(), error)
	})
	if !ok {
		return nil
	}
	client, received, done, err := w.openWire(e.ctx)
	if err != nil {
		return fmt.Errorf("count bytes on the network: %w", err)
	}
	defer done()
	before := received()
	reader, err := api.OpenFile(e.ctx, client, id, 0)
	if err != nil {
		return err
	}
	if _, err := reader.ReadAt(p, offset); err != nil {
		return err
	}
	r.Metrics["cold_wire"] = amount("bytes", float64(received()-before), 1)
	return nil
}
