package sharedlog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/remote"
)

const day = 24 * time.Hour

// network is a bucket behind a bad connection. Besides failing and losing
// answers it delivers some changes long after it gave up on them.
type network struct {
	*remote.Memory
	mu     sync.Mutex
	random *rand.Rand
	calm   bool
}

func (n *network) roll(max int) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.calm {
		return max - 1
	}
	return n.random.IntN(max)
}

func (n *network) delay() time.Duration {
	switch r := n.roll(1000); {
	case r < 2:
		return time.Duration(n.roll(5*24)) * time.Hour
	case r < 20:
		return time.Duration(n.roll(100)) * time.Minute
	default:
		return time.Duration(n.roll(300)) * time.Millisecond
	}
}

func newNetwork(seed uint64) *network {
	n := &network{Memory: remote.NewMemory(), random: rand.New(rand.NewPCG(seed, 1))}
	trouble := func(ctx context.Context, call, name string) error {
		select {
		case <-time.After(n.delay()):
		case <-ctx.Done():
			return ctx.Err()
		}
		if n.roll(40) == 0 {
			return fmt.Errorf("%s %s: %w", call, name, remote.ErrUnavailable)
		}
		return nil
	}
	n.Before, n.After = trouble, trouble
	return n
}

func (n *network) late(fn func(ctx context.Context) error) error {
	go func() {
		time.Sleep(time.Duration(n.roll(6*24*60)) * time.Minute)
		fn(context.Background())
	}()
	return remote.ErrUnavailable
}

func (n *network) Create(ctx context.Context, name string, data []byte) error {
	create := func(ctx context.Context) error { return n.Memory.Create(ctx, name, data) }
	if n.roll(40) == 0 {
		return n.late(create)
	}
	return create(ctx)
}

func (n *network) Delete(ctx context.Context, name string) error {
	remove := func(ctx context.Context) error { return n.Memory.Delete(ctx, name) }
	if n.roll(40) == 0 {
		return n.late(remove)
	}
	return remove(ctx)
}

const modelPage = 64 << 10

// history is what really happened, as the first computer to apply a round saw it.
type history struct {
	mu     sync.Mutex
	states map[int64]string
	nonces map[string]int64
	acked  map[string]int64
}

type computer struct {
	t      *testing.T
	name   string
	random *rand.Rand
	log    *Log
	truth  *history
	dir    string

	seq   int64
	pages [][]byte
	stats map[string]int
}

func (c *computer) state() string {
	var b strings.Builder
	for _, p := range c.pages {
		b.Write(p[:24])
		b.WriteByte('|')
	}
	return b.String()
}

func (c *computer) apply(r Round) {
	if r.Seq != c.seq+1 {
		c.t.Errorf("%s: got round %d after %d", c.name, r.Seq, c.seq)
	}
	for uint32(len(c.pages)) < r.Pages {
		c.pages = append(c.pages, make([]byte, modelPage))
	}
	c.pages = c.pages[:r.Pages]
	for _, p := range r.Changed {
		c.pages[p.No-1] = p.Data
	}
	c.seq = r.Seq
	c.check(r.Nonce)
}

func (c *computer) check(nonce string) {
	h := c.truth
	h.mu.Lock()
	defer h.mu.Unlock()
	if known, ok := h.states[c.seq]; !ok {
		h.states[c.seq] = c.state()
	} else if known != c.state() {
		c.t.Errorf("%s: the history forked at %d", c.name, c.seq)
	}
	if nonce != "" {
		if seq, ok := h.nonces[nonce]; ok && seq != c.seq {
			c.t.Errorf("%s: %s is both %d and %d", c.name, nonce, seq, c.seq)
		}
		h.nonces[nonce] = c.seq
	}
}

func (c *computer) change() Round {
	c.stats["changes"]++
	r := Round{
		Seq: c.seq + 1, Writer: c.name, Nonce: fmt.Sprintf("%s-%d", c.name, c.stats["changes"]),
		Schema: 7, Time: c.log.now(), PageSize: modelPage, Pages: uint32(max(1, len(c.pages)+c.random.IntN(7)-2)),
	}
	r.Pages = min(r.Pages, 40)
	for no := uint32(1); no <= r.Pages; no++ {
		if no == 1 || no > uint32(len(c.pages)) || c.random.IntN(20) == 0 {
			data := bytes.Repeat([]byte{byte(no)}, modelPage)
			copy(data, fmt.Sprintf("%-24s", r.Nonce))
			r.Changed = append(r.Changed, Page{no, data})
		}
	}
	return r
}

// catchUp applies rounds until there is none. It reports whether that worked.
func (c *computer) catchUp(ctx context.Context) bool {
	for {
		r, err := c.log.Read(ctx, c.seq+1)
		switch {
		case err == nil:
			c.apply(r)
		case errors.Is(err, fs.ErrNotExist):
			return true
		case errors.Is(err, ErrCompacted):
			c.stats["compacted"]++
			if !c.restore(ctx) {
				return false
			}
		default:
			c.tolerate(err)
			return false
		}
	}
}

// tolerate accepts only the errors that the network makes.
func (c *computer) tolerate(err error) {
	if err != nil && !unclear(err) && !strings.Contains(err.Error(), "Save it again") {
		c.t.Errorf("%s: %v", c.name, err)
	}
}

func (c *computer) restore(ctx context.Context) bool {
	file := filepath.Join(c.dir, c.name+"-new.db")
	defer os.Remove(file)
	s, err := c.log.Latest(ctx)
	if err == nil {
		err = c.log.Restore(ctx, s, file)
	}
	if errors.Is(err, ErrDamaged) && s.Name != "" {
		// Only a snapshot that was replaced long ago may lose its pieces.
		_, sizeErr := c.log.objects.Size(context.Background(), s.Name)
		for sizeErr != nil && unclear(sizeErr) {
			_, sizeErr = c.log.objects.Size(context.Background(), s.Name)
		}
		if errors.Is(sizeErr, fs.ErrNotExist) {
			c.stats["replaced"]++
			return false
		}
	}
	if err != nil {
		c.tolerate(err)
		return false
	}
	data, err := os.ReadFile(file)
	if err != nil {
		c.t.Error(err)
	}
	if s.Seq < c.seq {
		c.t.Errorf("%s: at %d and sent back to %d", c.name, c.seq, s.Seq)
	}
	c.seq, c.pages = s.Seq, nil
	for len(data) > 0 {
		c.pages = append(c.pages, data[:modelPage:modelPage])
		data = data[modelPage:]
	}
	c.stats["restores"]++
	c.check("")
	return true
}

func (c *computer) write(ctx context.Context) {
	r := c.change()
	for {
		err := c.log.Append(ctx, r)
		switch {
		case err == nil:
			c.stats["appended"]++
			c.truth.mu.Lock()
			c.truth.acked[r.Nonce] = r.Seq
			c.truth.mu.Unlock()
			c.apply(r)
			return
		case errors.Is(err, ErrTaken):
			c.stats["taken"]++
			return
		case !errors.Is(err, ErrUnknown):
			c.tolerate(err)
			return
		}
		c.stats["unknown"]++
		for {
			ctx := context.Background()
			got, err := c.log.Read(ctx, r.Seq)
			if err == nil {
				c.apply(got)
				return
			}
			if errors.Is(err, ErrCompacted) {
				return
			}
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			c.tolerate(err)
			time.Sleep(time.Second)
		}
		if c.random.IntN(2) == 0 {
			return
		}
	}
}

func (c *computer) save(ctx context.Context) {
	if c.seq == 0 {
		return
	}
	file := filepath.Join(c.dir, c.name+"-save.db")
	defer os.Remove(file)
	if err := os.WriteFile(file, bytes.Join(c.pages, nil), 0o600); err != nil {
		c.t.Error(err)
	}
	err := c.log.Save(ctx, Snapshot{Seq: c.seq, Schema: 7, PageSize: modelPage, Pages: uint32(len(c.pages)), Time: c.log.now()}, file)
	if !errors.Is(err, ErrCompacted) { // it is far behind
		c.tolerate(err)
	}
	if err == nil {
		c.stats["saves"]++
	}
}

func (c *computer) live(until time.Time) {
	for time.Now().Before(until) {
		ctx, cancel := context.WithCancel(context.Background())
		if c.random.IntN(2) == 0 {
			ctx, cancel = context.WithTimeout(context.Background(), time.Minute)
		}
		switch n := c.random.IntN(100); {
		case n < 55:
			// Often without a look first, so that several want the same round.
			if n < 20 || c.catchUp(ctx) {
				c.write(ctx)
			}
		case n < 70:
			c.catchUp(ctx)
		case n < 76:
			c.save(ctx)
		case n < 90:
			c.tolerate(c.log.Compact(ctx))
		}
		cancel()
		switch n := c.random.IntN(300); {
		case n == 0:
			time.Sleep(time.Duration(c.random.IntN(8*24)) * time.Hour)
		case n < 60:
			time.Sleep(time.Duration(c.random.IntN(120)) * time.Minute)
		default:
			time.Sleep(time.Duration(c.random.IntN(2000)) * time.Millisecond)
		}
	}
}

func TestModel(t *testing.T) {
	total := map[string]int{}
	for seed := range uint64(4) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) { model(t, seed, dir, total) })
		})
	}
	t.Log(total)
	for _, what := range []string{"appended", "taken", "unknown", "saves", "restores", "compacted", "removed"} {
		if total[what] == 0 {
			t.Errorf("the test never got to %q", what)
		}
	}
}

func model(t *testing.T, seed uint64, dir string, total map[string]int) {
	ctx := t.Context()
	bucket := newNetwork(seed)
	truth := &history{states: map[int64]string{}, nonces: map[string]int64{}, acked: map[string]int64{}}
	join := func(name string, i int, ahead time.Duration) *computer {
		c := &computer{t: t, name: name, truth: truth, dir: dir, stats: map[string]int{}, random: rand.New(rand.NewPCG(seed, uint64(i)))}
		for c.log == nil {
			l, err := Open(ctx, bucket, Options{Keep: 2 * day, Now: func() time.Time { return time.Now().Add(ahead) }})
			c.tolerate(err)
			c.log = l
		}
		return c
	}
	// No two clocks agree, and that of the last is off by years.
	computers := make([]*computer, 4)
	var wg sync.WaitGroup
	until := time.Now().Add(20 * day)
	for i := range computers {
		wg.Go(func() {
			computers[i] = join(fmt.Sprint("c", i), i, []time.Duration{0, -5 * time.Hour, 7 * time.Minute, 3000 * day}[i])
			computers[i].live(until)
		})
	}
	wg.Wait()
	time.Sleep(10 * day) // for everything that is still on the way
	bucket.mu.Lock()
	bucket.calm = true
	bucket.mu.Unlock()

	fresh := join("new", 9, 0)
	last := int64(0)
	for _, c := range append(computers, fresh) {
		if c.log.ID() != fresh.log.ID() {
			t.Error("the computers do not agree on the ID")
		}
		if !c.catchUp(ctx) {
			t.Fatalf("%s cannot catch up", c.name)
		}
		if last != 0 && c.seq != last {
			t.Errorf("%s ends at %d and not at %d", c.name, c.seq, last)
		}
		last = c.seq
		for what, n := range c.stats {
			total[what] += n
		}
	}
	for nonce, seq := range truth.acked {
		if truth.nonces[nonce] != seq {
			t.Errorf("%s was acknowledged as %d and is %d", nonce, seq, truth.nonces[nonce])
		}
	}
	there := 0
	bucket.List(ctx, logDir, "", func(remote.Object) error { there++; return nil })
	total["removed"] += int(last) - there
	total["rounds"] += int(last)
	s, err := fresh.log.Latest(ctx)
	if err == nil {
		err = fresh.log.Restore(ctx, s, filepath.Join(dir, "end.db"))
	}
	if err != nil {
		t.Error(err)
	}
}
