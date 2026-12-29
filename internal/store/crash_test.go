package store

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// The crash tests run the test binary again as a child that commits without
// pause, kill it, and look at what is left. BONITO_FUZZ=duration kills for
// longer.

const fzWorkers = 4

// fzCrashOp is enough to build the same request again in another process.
type fzCrashOp struct {
	Kind api.OpKind
	ID   string
	Path string
	To   string
	Base int64
	Seed uint64 // of the content
	Size int
}

type fzCrashSpec struct {
	Key string
	Ops []fzCrashOp
}

func fzBytes(seed uint64, size int) []byte {
	var key [32]byte
	for i := range 8 {
		key[i] = byte(seed >> (8 * i))
	}
	data := make([]byte, size)
	rand.NewChaCha8(key).Read(data)
	return data
}

// request builds the commit and returns the blocks it has to send first.
func (s fzCrashSpec) request() (api.CommitRequest, [][]byte) {
	req := api.CommitRequest{Key: s.Key, Message: s.Key}
	var blocks [][]byte
	for _, o := range s.Ops {
		op := api.Op{Kind: o.Kind, ID: o.ID, Path: o.Path, To: o.To, Base: o.Base}
		if o.Kind == api.OpPut {
			data := fzBytes(o.Seed, o.Size)
			op.Content = &api.Content{Size: int64(o.Size)}
			if o.Size > api.MaxInline || o.Size > 0 && o.Seed%4 == 0 {
				for b := range slices.Chunk(data, api.BlockSize) {
					op.Content.Blocks = append(op.Content.Blocks, api.HashBlock(b))
					blocks = append(blocks, b)
				}
			} else {
				op.Content.Inline = data
			}
		}
		req.Ops = append(req.Ops, op)
	}
	return req, blocks
}

func fzSend(ctx context.Context, d api.Drive, spec fzCrashSpec) (api.CommitResult, error) {
	req, blocks := spec.request()
	for _, b := range blocks {
		if err := d.PutBlock(ctx, api.HashBlock(b), b); err != nil {
			return api.CommitResult{}, err
		}
	}
	return d.Commit(ctx, req)
}

func fzDrive(t testing.TB, s *Store, secret, drive string) api.Drive {
	a, err := s.Account(secret, "")
	if err != nil {
		t.Fatal(err)
	}
	d, err := a.Open(context.Background(), drive)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func fzSetup(t *testing.T, dir string) (secret, drive string) {
	s := open(t, dir)
	defer s.Close()
	secret, _ = s.sign(t, api.Actor{User: "usr_boss", Name: "Boss", Label: "laptop"}, api.DeviceToken)
	a, err := s.Account(secret, "")
	if err != nil {
		t.Fatal(err)
	}
	info, err := a.CreateDrive(context.Background(), "crash")
	if err != nil {
		t.Fatal(err)
	}
	return secret, info.ID
}

// TestCrashChild is the process that gets killed. It does nothing unless
// another test starts it.
func TestCrashChild(t *testing.T) {
	dir := os.Getenv("BONITO_CRASH_DIR")
	if dir == "" {
		t.Skip("run by TestCrash")
	}
	ctx := context.Background()
	s := open(t, dir)
	d := fzDrive(t, s, os.Getenv("BONITO_CRASH_SECRET"), os.Getenv("BONITO_CRASH_DRIVE"))
	var round, inline int
	fmt.Sscan(os.Getenv("BONITO_CRASH_ROUND"), &round)
	fmt.Sscan(os.Getenv("BONITO_CRASH_INLINE"), &inline)
	var out sync.Mutex
	say := func(format string, args ...any) {
		out.Lock()
		defer out.Unlock()
		fmt.Printf("\n@"+format+"\n", args...)
	}
	var wg sync.WaitGroup
	for w := range fzWorkers {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(round), uint64(w)))
			folder := fmt.Sprintf("w%d", w)
			var mine []api.Entry
			page, err := d.List(ctx, api.ListOptions{Folder: folder})
			if err != nil && api.CodeOf(err) != api.CodeNotFound {
				panic(err)
			}
			mine = page.Entries
			for i := 0; ; i++ {
				spec := fzCrashSpec{Key: fmt.Sprintf("c%d-%d-%d", round, w, i)}
				used := map[string]bool{}
				for n := range 1 + rng.IntN(3) {
					size := rng.IntN(3000)
					switch x := rng.IntN(100); {
					case inline > 0:
						size = inline
					case x < 2:
						size = api.BlockSize + rng.IntN(5<<20) // up to 9 MiB
					case x < 12:
						size = 100<<10 + rng.IntN(600<<10)
					case x < 14:
						size = 0
					}
					op := fzCrashOp{Kind: api.OpPut, Seed: rng.Uint64(), Size: size, Path: fmt.Sprintf("%s/f%d-%d-%d", folder, round, i, n)}
					if len(mine) > 0 && rng.IntN(3) == 0 {
						e := mine[rng.IntN(len(mine))]
						if !used[e.ID] {
							used[e.ID] = true
							op.ID, op.Base, op.Path = e.ID, e.Rev, ""
							switch rng.IntN(5) {
							case 0:
								op.Kind, op.Size, op.Seed = api.OpDelete, 0, 0
							case 1:
								op.Kind, op.Size, op.Seed, op.To = api.OpMove, 0, 0, fmt.Sprintf("%s/m%d-%d-%d", folder, round, i, n)
							}
						}
					}
					spec.Ops = append(spec.Ops, op)
				}
				text, _ := json.Marshal(spec)
				say("TRY %s", text)
				res, err := fzSend(ctx, d, spec)
				if err != nil {
					say("ERR %s %v", spec.Key, err)
					return
				}
				answer, _ := json.Marshal(res)
				say("ACK %s %s", spec.Key, answer)
				for j, r := range res.Results {
					mine = slices.DeleteFunc(mine, func(e api.Entry) bool { return e.ID == r.Entry.ID })
					if spec.Ops[j].Kind != api.OpDelete {
						mine = append(mine, r.Entry)
					}
				}
			}
		})
	}
	wg.Wait()
	t.Fatal("the child stopped committing")
}

type fzChild struct {
	cmd    *exec.Cmd
	mu     sync.Mutex
	tried  map[string]fzCrashSpec
	acked  map[string]string
	errs   []string
	first  chan struct{}
	done   chan struct{}
	stderr strings.Builder
}

func fzStart(t *testing.T, dir, secret, drive string, round, inline int) *fzChild {
	c := &fzChild{tried: map[string]fzCrashSpec{}, acked: map[string]string{}, first: make(chan struct{}), done: make(chan struct{})}
	c.cmd = exec.Command(os.Args[0], "-test.run=^TestCrashChild$", "-test.timeout=2m")
	c.cmd.Env = append(os.Environ(), "BONITO_CRASH_DIR="+dir, "BONITO_CRASH_SECRET="+secret, "BONITO_CRASH_DRIVE="+drive,
		fmt.Sprintf("BONITO_CRASH_ROUND=%d", round), fmt.Sprintf("BONITO_CRASH_INLINE=%d", inline))
	c.cmd.Stderr = &c.stderr
	out, err := c.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(c.done)
		r := bufio.NewReader(out)
		var once sync.Once
		for {
			// A line cut off by the kill has no newline and is dropped.
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			kind, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
			c.mu.Lock()
			switch kind {
			case "@TRY":
				var spec fzCrashSpec
				if json.Unmarshal([]byte(rest), &spec) == nil {
					c.tried[spec.Key] = spec
				}
			case "@ACK":
				key, answer, _ := strings.Cut(rest, " ")
				c.acked[key] = answer
				once.Do(func() { close(c.first) })
			case "@ERR":
				c.errs = append(c.errs, rest)
			}
			c.mu.Unlock()
		}
	}()
	return c
}

func (c *fzChild) kill(t *testing.T) {
	c.cmd.Process.Kill()
	<-c.done
	c.cmd.Wait()
	if len(c.errs) > 0 || strings.Contains(c.stderr.String(), "panic") {
		t.Errorf("the child failed: %v %s", c.errs, c.stderr.String())
	}
}

// commitsOf counts the commits with a key as their message.
func commitsOf(t *testing.T, s *Store, key string) (n int, seq int64) {
	if err := s.read(context.Background(), func(q *conn) error {
		_, err := q.get(`SELECT COUNT(*), COALESCE(MAX(seq), 0) FROM commits WHERE message = ?`, []any{key}, &n, &seq)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n, seq
}

// changes reports whether an answer is of a commit that used a seq: one whose
// ops all left things as they were does not.
func changes(answer string) bool {
	var res api.CommitResult
	json.Unmarshal([]byte(answer), &res)
	return slices.ContainsFunc(res.Results, func(r api.OpResult) bool { return r.Outcome != api.Unchanged })
}

// kept checks that an acknowledged commit is there with exactly its content.
func kept(t *testing.T, d api.Drive, spec fzCrashSpec, res api.CommitResult) {
	t.Helper()
	ctx := context.Background()
	page, err := d.Changes(ctx, res.Seq-1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != len(spec.Ops) {
		t.Fatalf("%s: %d results for %d ops", spec.Key, len(res.Results), len(spec.Ops))
	}
	for i, op := range spec.Ops {
		want := res.Results[i].Entry
		if res.Results[i].Outcome == api.Unchanged {
			continue
		}
		there := slices.ContainsFunc(page.Changes, func(c api.Change) bool {
			return c.Seq == res.Seq && c.Entry.ID == want.ID && c.Kind == op.Kind && c.Entry.Path == want.Path && c.Entry.CID == want.CID
		})
		if !there {
			t.Errorf("%s: op %d (%s %s) is not in the changes of seq %d", spec.Key, i, op.Kind, want.Path, res.Seq)
		}
		if op.Kind != api.OpPut {
			continue
		}
		m, err := d.Manifest(ctx, want.ID, res.Seq)
		if err != nil {
			t.Errorf("%s: %s: %v", spec.Key, want.Path, err)
			continue
		}
		var data []byte
		for _, h := range m.Blocks {
			r, err := d.ReadBlock(ctx, h, 0, -1)
			if err != nil {
				t.Errorf("%s: %s: %v", spec.Key, want.Path, err)
				break
			}
			b, err := io.ReadAll(r)
			r.Close()
			if err != nil || api.HashBlock(b) != h {
				t.Errorf("%s: %s: block %.8s came back wrong: %v", spec.Key, want.Path, h, err)
			}
			data = append(data, b...)
		}
		if api.HashBlock(data) != api.HashBlock(fzBytes(op.Seed, op.Size)) {
			t.Errorf("%s: %s has %d bytes that are not the %d sent", spec.Key, want.Path, len(data), op.Size)
		}
	}
}

func TestCrash(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	ctx := context.Background()
	dir := t.TempDir()
	secret, drive := fzSetup(t, dir)
	seed := uint64(time.Now().UnixNano())
	fmt.Sscan(os.Getenv("BONITO_SEED"), &seed)
	rng := rand.New(rand.NewPCG(seed, 5))
	var until time.Time
	if v := os.Getenv("BONITO_FUZZ"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatalf("BONITO_FUZZ: %v", err)
		}
		until = time.Now().Add(d)
	}
	type done struct {
		spec   fzCrashSpec
		answer string
	}
	var all []done
	kills, unacked, lost, applied, verified := 0, 0, 0, 0, 0
	for ; kills < 32 || time.Now().Before(until); kills++ {
		// A long run starts over before the folder gets large.
		if kills > 0 && kills%200 == 0 {
			dir = t.TempDir()
			secret, drive = fzSetup(t, dir)
			all = nil
		}
		c := fzStart(t, dir, secret, drive, kills, 0)
		if rng.IntN(5) == 0 {
			time.Sleep(time.Duration(rng.IntN(150)) * time.Millisecond) // may hit the opening
		} else {
			select {
			case <-c.first:
			case <-c.done:
			case <-time.After(10 * time.Second):
			}
			time.Sleep(time.Duration(rng.IntN(120)) * time.Millisecond)
		}
		c.kill(t)

		s := open(t, dir)
		d := fzDrive(t, s, secret, drive)
		check := func(when string) {
			if err := fzCheck(s); err != nil {
				t.Fatalf("seed %d, kill %d, %s: %v", seed, kills, when, err)
			}
		}
		check("after the kill")
		keys := make([]string, 0, len(c.tried))
		for key := range c.tried {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			spec := c.tried[key]
			answer, ok := c.acked[key]
			before, _ := commitsOf(t, s, key)
			if ok {
				if before != 1 && changes(answer) {
					t.Fatalf("seed %d: acknowledged commit %s is there %d times", seed, key, before)
				}
			} else {
				unacked++
				if before == 1 {
					applied++
				} else {
					lost++
					for _, op := range spec.Ops {
						if p := op.Path + op.To; p != "" {
							if _, err := d.Stat(ctx, p); err == nil {
								t.Fatalf("seed %d: %s was not committed, yet %s is there", seed, key, p)
							}
						}
					}
				}
			}
			var res api.CommitResult
			var err error
			if ok {
				// A retry of what was acknowledged needs no blocks.
				req, _ := spec.request()
				res, err = d.Commit(ctx, req)
			} else {
				res, err = fzSend(ctx, d, spec)
			}
			if err != nil {
				t.Fatalf("seed %d: retry of %s (acknowledged %v): %v", seed, key, ok, err)
			}
			text, _ := json.Marshal(res)
			if ok && string(text) != answer {
				t.Fatalf("seed %d: retry of %s answers\n%s\nwas\n%s", seed, key, text, answer)
			}
			req, _ := spec.request()
			again, err := d.Commit(ctx, req)
			if second, _ := json.Marshal(again); err != nil || string(second) != string(text) {
				t.Fatalf("seed %d: second retry of %s: %v %s", seed, key, err, second)
			}
			if n, seq := commitsOf(t, s, key); changes(string(text)) && (n != 1 || seq != res.Seq) {
				t.Fatalf("seed %d: %s applied %d times, seq %d, answer %d", seed, key, n, seq, res.Seq)
			}
			kept(t, d, spec, res)
			all = append(all, done{spec, string(text)})
			verified++
		}
		check("after the retries")
		if kills%8 == 7 {
			for _, a := range all {
				var res api.CommitResult
				json.Unmarshal([]byte(a.answer), &res)
				kept(t, d, a.spec, res)
			}
			if got, err := s.Verify(ctx, true); err != nil || len(got.Problems) > 0 {
				t.Fatalf("seed %d, kill %d: %+v %v", seed, kills, got, err)
			}
		}
		s.Close()
		if t.Failed() {
			t.Fatalf("seed %d, kill %d", seed, kills)
		}
	}
	t.Logf("seed %d: %d kills, %d commits verified, %d were unacknowledged at the kill (%d had been applied, %d had not)",
		seed, kills, verified, unacked, applied, lost)
}

// TestCrashCopyWhileRunning copies the data folder of a running server part by
// part, as a naive backup would, and says what the copy is like. It fails only
// when it cannot run.
func TestCrashCopyWhileRunning(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	trials := 3
	if os.Getenv("BONITO_FUZZ") != "" {
		trials = 15
	}
	orders := [][]string{{"bonito.db", "bonito.db-wal", "blocks"}, {"blocks", "bonito.db-wal", "bonito.db"}}
	for _, order := range orders {
		tally := map[string]int{}
		var example string
		for trial := range trials {
			dir, copyDir := t.TempDir(), t.TempDir()
			secret, drive := fzSetup(t, dir)
			c := fzStart(t, dir, secret, drive, trial, 60000)
			select {
			case <-c.first:
			case <-time.After(10 * time.Second):
				t.Fatal("the child committed nothing")
			}
			time.Sleep(time.Duration(200+200*trial%900) * time.Millisecond)
			c.mu.Lock()
			before := map[string]string{}
			for k, v := range c.acked {
				before[k] = v
			}
			c.mu.Unlock()
			for i, part := range order {
				if i > 0 {
					time.Sleep(300 * time.Millisecond) // a large folder takes a while
				}
				if err := fzCopy(filepath.Join(dir, part), filepath.Join(copyDir, part)); err != nil {
					tally["copying failed"]++
					example = err.Error()
				}
			}
			c.kill(t)
			s, err := Open(copyDir, Options{})
			if err != nil {
				tally["does not open"]++
				example = err.Error()
				continue
			}
			err = fzCheck(s)
			missing := 0
			for key := range before {
				var n int
				if rerr := s.read(context.Background(), func(q *conn) error {
					_, err := q.get(`SELECT COUNT(*) FROM commits WHERE message = ?`, []any{key}, &n)
					return err
				}); rerr != nil {
					err = rerr
					break
				}
				if n == 0 {
					missing++
				}
			}
			switch {
			case err != nil:
				tally["opens but is broken"]++
				example = err.Error()
			case missing > 0:
				tally["sound but lacks commits acknowledged before the copy began"]++
				example = fmt.Sprintf("%d of %d missing", missing, len(before))
			default:
				tally["sound with everything acknowledged before the copy began"]++
			}
			s.Close()
		}
		if len(example) > 700 {
			example = example[:700]
		}
		t.Logf("copy order %v, %d trials: %v; last problem: %s", order, trials, tally, example)
	}
}

func fzCopy(from, to string) error {
	return filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			// Blocks being written come and go.
			if os.IsNotExist(err) && strings.Contains(path, "tmp") {
				return nil
			}
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) && strings.Contains(path, "tmp") {
			return nil
		}
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
}
