package vfs

import (
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

var (
	chaosSeeds = flag.Int("chaos.seeds", 6, "how many random runs")
	chaosFrom  = flag.Uint64("chaos.from", 1, "the first seed")
	chaosSeed  = flag.Uint64("chaos.seed", 0, "run only this seed")
	chaosSteps = flag.Int("chaos.steps", 120, "steps in a run")
)

// Several computers work on the same few files at random, while networks fail
// and processes die. Afterwards all must agree, and every line that a write
// acknowledged must be in some file, unless someone who had it before their
// eyes removed it.
func TestChaos(t *testing.T) {
	first, count := *chaosFrom, *chaosSeeds
	if *chaosSeed != 0 {
		first, count = *chaosSeed, 1
	}
	if testing.Short() {
		count = min(count, 3)
	}
	for seed := first; seed < first+uint64(count); seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			chaos(t, seed, *chaosSteps)
		})
	}
}

type chaosRun struct {
	*testing.T
	rng     *rand.Rand
	tokens  int
	acked   map[string]string // token to where it was written
	removed map[string]bool
}

func (c *chaosRun) token(r *rig, path string) string {
	c.tokens++
	return fmt.Sprintf("%s-%d", r.name, c.tokens)
}

func (c *chaosRun) gone(text string) {
	for line := range strings.SplitSeq(text, "\n") {
		c.removed[line] = true
	}
}

func chaos(t *testing.T, seed uint64, steps int) {
	m := apitest.NewMem("team")
	c := &chaosRun{T: t, rng: rand.New(rand.NewPCG(seed, 99)), acked: map[string]string{}, removed: map[string]bool{}}
	rigs := []*rig{newRig(t, m, "ada"), newRig(t, m, "bob"), newRig(t, m, "cyd")}
	for i, r := range rigs {
		r.drive.name = fmt.Sprintf("%d/%s", seed, r.name)
		r.drive.rng = rand.New(rand.NewPCG(seed, uint64(i)))
		r.drive.mu.Lock()
		r.drive.fail = []float64{0, 0.02, 0.15}[c.rng.IntN(3)]
		r.drive.mu.Unlock()
	}
	for range steps {
		r := rigs[c.rng.IntN(len(rigs))]
		c.step(r)
		if c.rng.IntN(3) == 0 {
			time.Sleep(time.Duration(c.rng.IntN(250)) * time.Millisecond)
		}
		if t.Failed() {
			return
		}
	}
	for _, r := range rigs {
		r.drive.partition(false)
		r.drive.mu.Lock()
		r.drive.fail = 0
		r.drive.mu.Unlock()
	}
	// A change of one can make work for another.
	for quiet := 0; quiet < 2; {
		before := rigs[0].seq(m)
		for _, r := range rigs {
			r.flush()
			r.waitFor("all news", func() bool { return r.fs.Seq() >= r.seq(m) })
		}
		// Files that wait for a decision are only hidden from who deleted them.
		if c.decide(rigs[0]) > 0 {
			quiet = 0
			for _, r := range rigs {
				r.waitFor("the decision", func() bool { return len(r.fs.Status().Held) == 0 })
			}
			continue
		}
		if quiet++; rigs[0].seq(m) != before {
			quiet = 0
		}
	}
	want := server(t, m)
	for _, r := range rigs {
		r.waitFor("news", func() bool {
			r.fs.mu.Lock()
			defer r.fs.mu.Unlock()
			return r.fs.seq == r.seq(m) && len(r.fs.late) == 0
		})
		r.waitFor("empty folders gone", func() bool { r.fs.mu.Lock(); defer r.fs.mu.Unlock(); return len(r.fs.hollow) == 0 })
		equal(t, r.name, r.tree(), want)
		r.do(r.fs.Close())
		r.open()
		equal(t, r.name+" after a restart", r.tree(), want)
	}
	found := map[string]bool{}
	for p, text := range want {
		if strings.Contains(p, swapName) {
			t.Errorf("%s was left behind", p)
		}
		for line := range strings.SplitSeq(text, "\n") {
			found[line] = true
		}
	}
	lost := 0
	for tok, where := range c.acked {
		if !found[tok] && !c.removed[tok] {
			t.Errorf("lost %s, written to %s", tok, where)
			trace(t, m, tok)
			lost++
		}
	}
	t.Logf("seed %d: %d lines written, %d files left, seq %d", seed, len(c.acked), len(want), rigs[0].seq(m))
}

func (c *chaosRun) pick(r *rig, folders bool) (string, bool) {
	var all []string
	r.fs.mu.Lock()
	for _, n := range r.fs.nodes {
		if n.Folder == folders && n != r.fs.root && r.fs.reachable(n) {
			all = append(all, r.fs.path(n))
		}
	}
	r.fs.mu.Unlock()
	if len(all) == 0 {
		return "", false
	}
	slices.Sort(all)
	return all[c.rng.IntN(len(all))], true
}

func (c *chaosRun) place(r *rig) string {
	name := fmt.Sprintf("f%d.txt", c.rng.IntN(5))
	if dir, ok := c.pick(r, true); ok && c.rng.IntN(2) == 0 {
		return dir + "/" + name
	}
	return name
}

// ok ignores what can go wrong when others change the same files.
func (c *chaosRun) ok(r *rig, what string, err error) bool {
	if testing.Verbose() {
		fmt.Printf("%s STEP %s %s: %v\n", time.Now().Format("05.000"), r.drive.name, what, err)
	}
	for _, fine := range []error{syscall.ENOENT, syscall.EEXIST, syscall.ENOTEMPTY, syscall.ESTALE, syscall.EISDIR, syscall.ENOTDIR, syscall.EINVAL, syscall.EXDEV} {
		if errors.Is(err, fine) {
			return false
		}
	}
	if err != nil && r.drive.down.Load() && errors.Is(err, syscall.EIO) {
		return false
	}
	if err != nil && errors.Is(err, syscall.EIO) {
		return false // one failed fetch
	}
	if err != nil {
		c.Errorf("%s: %s: %v", r.name, what, err)
	}
	return err == nil
}

func (c *chaosRun) read(r *rig, path string) (string, bool) {
	for range 200 {
		text, err := r.read(path)
		switch {
		case err == nil:
			return text, true
		case errors.Is(err, syscall.EIO) && !r.drive.down.Load():
			time.Sleep(time.Millisecond)
		default:
			return "", false
		}
	}
	return "", false
}

func (c *chaosRun) step(r *rig) {
	switch x := c.rng.IntN(100); {
	case x < 12:
		p := c.place(r)
		if _, err := r.walk(p); err == nil {
			return
		}
		tok := c.token(r, p)
		if c.ok(r, "create "+p+" "+tok, r.save(p, tok+"\n")) {
			c.acked[tok] = p
		}
	case x < 40: // edit in place, or through a file renamed over it
		p, ok := c.pick(r, false)
		if !ok {
			return
		}
		text, ok := c.read(r, p)
		if !ok {
			return
		}
		tok := c.token(r, p)
		lines := strings.SplitAfter(text, "\n")
		at := c.rng.IntN(len(lines))
		text = strings.Join(slices.Insert(lines, at, tok+"\n"), "")
		if c.rng.IntN(2) == 0 {
			if c.ok(r, "edit "+p+" "+tok, r.save(p, text)) {
				c.acked[tok] = p
			}
			return
		}
		if _, err := r.walk(p + ".tmp"); err == nil {
			return // someone else's, and maybe edited
		}
		if !c.ok(r, "write beside "+p+" "+tok, r.save(p+".tmp", text)) {
			return
		}
		if c.ok(r, "replace "+p, r.move(p+".tmp", p)) {
			c.acked[tok] = p
		}
	case x < 48:
		p, ok := c.pick(r, false)
		if !ok {
			return
		}
		ino, err := r.walk(p)
		if err != nil || r.drive.down.Load() {
			return
		}
		if c.ok(r, "delete "+p, r.remove(p)) {
			// What it held at the very end.
			for range 200 {
				text, err := r.readIno(ino)
				if err == nil {
					c.gone(text)
					return
				}
				time.Sleep(time.Millisecond)
			}
			c.Errorf("%s: cannot read %s after deleting it", r.name, p)
		}
	case x < 60:
		p, ok := c.pick(r, false)
		if ok {
			to := c.place(r)
			if _, err := r.walk(to); err != nil {
				c.ok(r, "move "+p, r.fsMove(p, to))
			}
		}
	case x < 68:
		p, ok := c.pick(r, true)
		if ok {
			to := fmt.Sprintf("d%d", c.rng.IntN(4))
			if in, ok := c.pick(r, true); ok && c.rng.IntN(2) == 0 {
				to = in + "/" + to
			}
			c.ok(r, "move folder "+p+" to "+to, r.move(p, to))
		}
	case x < 76:
		p := fmt.Sprintf("d%d", c.rng.IntN(4))
		if in, ok := c.pick(r, true); ok && c.rng.IntN(2) == 0 {
			p = in + "/" + p
		}
		c.ok(r, "mkdir "+p, r.mkdir(p))
	case x < 82:
		if p, ok := c.pick(r, true); ok {
			dir, name := splitPath(p)
			if d, err := r.walk(dir); err == nil {
				c.ok(r, "rmdir "+p, r.fs.Rmdir(bg, d, name))
			}
		}
	case x < 92:
		r.drive.partition(!r.drive.down.Load())
		c.ok(r, fmt.Sprint("down=", r.drive.down.Load()), nil)
	case x < 97:
		c.ok(r, "crash", nil)
		r.crash()
		r.open()
	default:
		c.decide(r)
	}
}

// decide approves or refuses every delete that waits.
func (c *chaosRun) decide(r *rig) int {
	owner := r.drive.Drive
	holds, err := owner.Holds(bg)
	if err != nil {
		c.Error(err)
	}
	for _, h := range holds {
		if _, err := apitest.Settle(bg, owner, h.ID, c.rng.IntN(2) == 0); err != nil && api.CodeOf(err) != api.CodeNotFound {
			c.Error(err)
		}
	}
	return len(holds)
}

func (r *rig) fsMove(from, to string) error {
	fd, fn := splitPath(from)
	td, tn := splitPath(to)
	a, err := r.walk(fd)
	if err != nil {
		return err
	}
	b, err := r.walk(td)
	if err != nil {
		return err
	}
	return r.fs.Rename(bg, a, fn, b, tn, true)
}

// trace shows what happened on the server to the file that held a line.
func trace(t *testing.T, m *apitest.Mem, tok string) {
	d := m.Open(apitest.Grant{Actor: actor("reader")})
	page, err := d.Changes(bg, 0, 1000)
	if err != nil {
		t.Error(err)
	}
	held := map[string]bool{}
	for _, c := range page.Changes {
		if c.Entry.Kind != api.File {
			continue
		}
		data, _ := apitest.ReadAll(bg, d, c.Entry.ID, c.Entry.Rev)
		has := strings.Contains(string(data), tok+"\n")
		if has || held[c.Entry.ID] {
			t.Logf("  %d %s by %s: %s %s deleted=%v %q", c.Seq, c.Kind, c.Entry.Actor.Name, c.Entry.ID, c.Entry.Path, c.Entry.Deleted, data)
		}
		held[c.Entry.ID] = has || held[c.Entry.ID]
	}
}
