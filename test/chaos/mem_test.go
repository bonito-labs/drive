package chaos

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

var (
	seed  = flag.Uint64("chaos.seed", 1, "first seed")
	seeds = flag.Int("chaos.seeds", 0, "how many seeds, 0 for the default")
	steps = flag.Int("chaos.steps", 500, "steps of each simulated run")
)

// memory is apitest.Mem as a target, with one planted bug or none.
type memory struct {
	mu   sync.Mutex
	m    *apitest.Mem
	bug  string
	n    int // counts calls, so a bug can strike now and then
	open []*caller
	log  []logged
	done map[string]api.CommitResult // so that a planted bug changes a repeat the same way

	commits int
	later   atomic.Int64 // how far the clock of m is ahead
}

type logged struct {
	c    *caller
	hash string
	data []byte
	req  api.CommitRequest
}

type caller struct {
	api.Drive
	t     *memory
	grant apitest.Grant
	stale map[string]api.Entry
}

func newMemory(bug string) *memory {
	t := &memory{bug: bug, done: map[string]api.CommitResult{}}
	t.m = t.empty()
	return t
}

func (t *memory) empty() *apitest.Mem {
	m := apitest.NewMem("chaos")
	m.SetClock(func() time.Time { return time.Now().Add(time.Duration(t.later.Load())) })
	return m
}

func (t *memory) Open(g apitest.Grant) (api.Drive, error) {
	c := &caller{t: t, grant: g, Drive: t.m.Open(g), stale: map[string]api.Entry{}}
	t.open = append(t.open, c)
	return c, nil
}

func (t *memory) every(n int) bool { t.n++; return t.n%n == 0 }

func (t *memory) Crash() error {
	switch t.bug {
	case "a crash loses the last commits":
		t.m = t.empty()
		for _, c := range t.open {
			c.Drive = t.m.Open(c.grant)
		}
		t.log = t.log[:max(0, len(t.log)-2)]
		for _, l := range t.log {
			if l.data != nil {
				if err := l.c.Drive.PutBlock(context.Background(), l.hash, l.data); err != nil {
					return err
				}
				continue
			}
			if _, err := l.c.Drive.Commit(context.Background(), l.req); err != nil {
				return err
			}
		}
	default:
		for _, c := range t.open {
			c.Drive = t.m.Open(c.grant)
		}
	}
	return nil
}

func (c *caller) Stat(ctx context.Context, p string) (api.Entry, error) {
	e, err := c.Drive.Stat(ctx, p)
	if c.t.bug == "reads are served from an old cache" && c.t.every(5) {
		if old, ok := c.stale[p]; ok {
			return old, nil
		}
	}
	if err == nil {
		c.stale[p] = e
	}
	return e, err
}

func (c *caller) Changes(ctx context.Context, after int64, limit int) (api.ChangePage, error) {
	page, err := c.Drive.Changes(ctx, after, limit)
	if n := len(page.Changes); err == nil && n > 1 {
		switch c.t.bug {
		case "the feed drops a change":
			if c.t.every(7) {
				page.Changes = slices.Delete(slices.Clone(page.Changes), n/2, n/2+1)
			}
		case "a page splits a commit":
			if page.Changes[n-1].Seq == page.Changes[n-2].Seq {
				page.Changes, page.Next, page.More = page.Changes[:n-1], page.Changes[n-1].Seq, true
			}
		case "the feed skips the newest commit":
			if !page.More && c.t.every(5) {
				last := page.Changes[n-1].Seq
				page.Changes = slices.DeleteFunc(slices.Clone(page.Changes), func(ch api.Change) bool { return ch.Seq == last })
			}
		}
	}
	return page, err
}

func (c *caller) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	if c.t.bug == "a block is damaged" && hash[0] == '7' {
		return io.NopCloser(strings.NewReader("damaged")), nil
	}
	return c.Drive.ReadBlock(ctx, hash, offset, length)
}

func (c *caller) PutBlock(ctx context.Context, hash string, data []byte) error {
	err := c.Drive.PutBlock(ctx, hash, data)
	if err == nil {
		c.t.log = append(c.t.log, logged{c: c, hash: hash, data: data})
	}
	return err
}

func (c *caller) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	page, err := c.Drive.List(ctx, opt)
	if n := len(page.Entries); c.t.bug == "a listing leaves out its last entry" && n > 3 {
		page.Entries = page.Entries[:n-1]
	}
	return page, err
}

func (c *caller) rebase(ctx context.Context, op *api.Op) bool {
	id := op.ID
	if id == "" {
		if e, err := c.Drive.Stat(ctx, op.Path); err == nil {
			id = e.ID
		}
	}
	e, err := c.Drive.StatID(ctx, id)
	if err != nil || e.Rev == op.Base {
		return false
	}
	op.Base = e.Rev
	return true
}

func (c *caller) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	switch c.t.bug {
	case "", "a crash loses the last commits", "a repeated commit is applied again":
		return c.commit(ctx, req)
	}
	if result, ok := c.t.done[req.Key]; ok {
		return result, nil
	}
	result, err := c.commit(ctx, req)
	if err == nil {
		c.t.done[req.Key] = result
	}
	return result, err
}

func (c *caller) commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	// A delete of a file that its maker made lately needs no person, so some
	// files have to grow old for anything to be held.
	if c.t.commits++; c.t.commits%30 == 0 {
		c.t.later.Add(int64(2 * time.Hour))
	}
	sent := req
	req.Ops = slices.Clone(req.Ops)
	first := &req.Ops[0]
	switch c.t.bug {
	case "last writer wins":
		if first.Kind == api.OpPut {
			c.rebase(ctx, first)
		}
	case "a merge takes one side":
		if first.Kind == api.OpPut && first.Base != 0 && first.OnConflict != api.Refuse && c.rebase(ctx, first) {
			result, err := c.Drive.Commit(ctx, req)
			if err == nil && result.Results[0].Outcome == api.Applied {
				result.Results[0].Outcome = api.Merged
			}
			return result, err
		}
	case "a delete ignores newer edits":
		if first.Kind == api.OpDelete {
			c.rebase(ctx, first)
		}
	case "a folder delete ignores new work inside":
		if first.Kind == api.OpDelete {
			if e, err := c.Drive.StatID(ctx, first.ID); err == nil && e.Kind == api.Folder {
				info, _ := c.Drive.Info(ctx)
				first.Base = info.Seq
			}
		}
	case "a move ignores newer edits":
		if first.Kind == api.OpMove {
			c.rebase(ctx, first)
		}
	case "it says saved before it saves":
		if first.Kind == api.OpPut && c.t.every(60) {
			info, _ := c.Drive.Info(ctx)
			return api.CommitResult{Seq: info.Seq + 1, Results: slices.Repeat([]api.OpResult{{Outcome: api.Applied, Entry: api.Entry{ID: "ent_none", Path: first.Path, Rev: info.Seq + 1}}}, len(req.Ops))}, nil
		}
	case "a repeated commit is applied again":
		c.t.n++
		req.Key = fmt.Sprintf("%s/%d", req.Key, c.t.n)
	case "a commit is applied in parts":
		if len(req.Ops) > 1 && c.t.every(2) {
			half := req
			half.Ops = req.Ops[:1]
			if _, err := c.Drive.Commit(ctx, half); err != nil {
				return api.CommitResult{}, err
			}
			return api.CommitResult{}, errors.New("crashed in the middle")
		}
	case "a commit leaves out an op":
		if n := len(req.Ops); n > 1 {
			req.Ops = req.Ops[:n-1]
			result, err := c.Drive.Commit(ctx, req)
			if err == nil {
				result.Results = append(result.Results, result.Results[0])
			}
			return result, err
		}
	case "a conflict copy is promised but not made":
		if first.OnConflict == api.Copy && len(req.Ops) == 1 {
			try := req
			try.Ops = slices.Clone(req.Ops)
			try.Ops[0].OnConflict = api.Merge
			result, err := c.Drive.Commit(ctx, try)
			var refusal *api.Error
			if errors.As(err, &refusal) && refusal.Current != nil && !refusal.Current.Deleted {
				info, _ := c.Drive.Info(ctx)
				lie := *refusal.Current
				lie.Path += " (conflict)"
				return api.CommitResult{Seq: info.Seq, Results: []api.OpResult{{Outcome: api.Copied, Entry: *refusal.Current, Copy: &lie}}}, nil
			}
			return result, err
		}
	case "a restore brings back the wrong revision":
		if first.Kind == api.OpRestore && first.RestoreRev != 0 {
			first.RestoreRev = 0
		}
	case "content is cut short":
		if first.Kind == api.OpPut && len(first.Content.Inline) > 200 {
			body := first.Content.Inline[:200]
			first.Content = &api.Content{Size: 200, Inline: body}
		}
	case "a held delete is applied anyway":
		if first.Kind == api.OpDelete {
			result, err := c.Drive.Commit(ctx, req)
			if api.CodeOf(err) == api.CodeHeld {
				req.Deletes, req.Key = api.GuardMeant, req.Key+"/now" // Message still names the attempt
				_, _ = c.Drive.Commit(ctx, req)
			}
			return result, err
		}
	case "a stale write is refused but applied":
		if first.Kind == api.OpPut && first.OnConflict == api.Refuse {
			if _, err := c.Drive.Commit(ctx, req); api.CodeOf(err) == api.CodeStale && c.rebase(ctx, first) {
				_, _ = c.Drive.Commit(ctx, req)
				return api.CommitResult{}, err
			}
		}
	}
	result, err := c.Drive.Commit(ctx, req)
	if err == nil {
		c.t.log = append(c.t.log, logged{c: c, req: sent})
	}
	return result, err
}

// bugs says for each planted bug what the checker has to call it.
var bugs = map[string]string{
	"a crash loses the last commits":           "LOST: ",
	"reads are served from an old cache":       "STALE READ",
	"the feed drops a change":                  "left out the change",
	"a page splits a commit":                   "left out the change",
	"the feed skips the newest commit":         "left out the change",
	"a block is damaged":                       "cannot be read",
	"a listing leaves out its last entry":      "leaves out",
	"last writer wins":                         "OVERWROTE",
	"a merge takes one side":                   "BAD MERGE",
	"a delete ignores newer edits":             "STALE: deleted",
	"a folder delete ignores new work inside":  "STALE: deleted folder",
	"a move ignores newer edits":               "STALE: moved",
	"it says saved before it saves":            "LOST: ",
	"a repeated commit is applied again":       "applied twice",
	"a commit is applied in parts":             "neither in",
	"a commit leaves out an op":                "LOST: answered",
	"a conflict copy is promised but not made": "neither in",
	"a restore brings back the wrong revision": "restored content",
	"content is cut short":                     "does not hold the content",
	"a stale write is refused but applied":     "but is commit",
	"a held delete is applied anyway":          "but is commit",
}

func plan(seed uint64) Plan { return Plan{Seed: seed, Clients: 5, Steps: *steps} }

func TestMemKeepsEveryEdit(t *testing.T) {
	n := *seeds
	if n == 0 {
		n = 60
		if testing.Short() {
			n = 12
		}
	}
	for i := range uint64(n) {
		s := *seed + i
		t.Run(fmt.Sprint(s), func(t *testing.T) {
			t.Parallel()
			report, rec, err := Simulate(t.Context(), newMemory(""), plan(s))
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Violations) > 0 {
				t.Errorf("seed %d:\n%s", s, strings.Join(report.Violations, "\n"))
				trace := rec.Trace()
				t.Logf("last steps:\n%s", strings.Join(trace[max(0, len(trace)-30):], "\n"))
			}
			t.Log(report)
		})
	}
}

// What someone saved in a folder after its delete was asked for stays. It may be
// gone again when a person approves, and then nothing is lost with the folder.
func TestCheckerOnApprovedDeletes(t *testing.T) {
	type world struct {
		x, f api.Entry
		ann  func(ops ...api.Op) api.Entry
	}
	for name, c := range map[string]struct {
		before    func(w world) []api.Op // what the agent asks for first, in the same hold
		meanwhile func(w world)
		sent      func(w world) int64 // the base that really goes out, for a server that does not look
		want      string
	}{
		"nothing happened": {},
		"changed":          {meanwhile: func(w world) { w.ann(put("x/f", w.f.Rev)) }},
		"changed and deleted again": {meanwhile: func(w world) {
			e := w.ann(put("x/f", w.f.Rev))
			w.ann(api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
		}},
		"changed and moved out": {meanwhile: func(w world) {
			e := w.ann(put("x/f", w.f.Rev))
			w.ann(api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "y/f"})
		}},
		"changed by the hold itself": {before: func(w world) []api.Op {
			return []api.Op{{Kind: api.OpDelete, Path: "z", Base: w.f.Rev}, put("x/f", w.f.Rev)}
		}},
		"deleted with the change": {want: "STALE", sent: func(w world) int64 { return w.ann(put("x/f", w.f.Rev)).Rev }},
	} {
		t.Run(name, func(t *testing.T) {
			m := apitest.NewMem("chaos")
			rec, n := &Record{}, 0
			ann := m.Open(apitest.Grant{Actor: api.Actor{User: "u1", Label: "ann"}})
			bot := m.Open(apitest.Grant{Actor: api.Actor{User: "u1", Label: "bot", Kind: api.AgentToken}})
			attempt := func(who string, ops ...api.Op) *Attempt {
				n++
				key := fmt.Sprint(who, n)
				a := &Attempt{Client: who, Req: api.CommitRequest{Key: key, Message: key, Ops: ops}, Bodies: make([][]byte, len(ops))}
				for i, op := range ops {
					if op.Kind == api.OpPut {
						a.Bodies[i] = op.Content.Inline
					}
				}
				rec.begin(a)
				return a
			}
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			w := world{ann: func(ops ...api.Op) api.Entry {
				t.Helper()
				a := attempt("ann", ops...)
				done, err := ann.Commit(t.Context(), a.Req)
				must(err)
				a.Result, a.End = &done, rec.now()
				return done.Results[0].Entry
			}}
			var ops []api.Op
			for i := range 30 {
				ops = append(ops, put(fmt.Sprint("x/", i), 0), put(fmt.Sprint("z/", i), 0))
			}
			w.ann(append(ops, put("y/g", 0))...)
			w.f = w.ann(put("x/f", 0))
			var err error
			w.x, err = ann.Stat(t.Context(), "x")
			must(err)
			held := map[*Attempt]api.CommitRequest{}
			hold := func(sent func(world) int64, ops ...api.Op) {
				a := attempt("bot", ops...)
				a.Held, held[a] = true, a.Req
				if sent != nil {
					req := a.Req
					req.Ops = slices.Clone(req.Ops)
					req.Ops[0].Base = sent(w)
					held[a] = req
				}
				if _, err := bot.Commit(t.Context(), held[a]); api.CodeOf(err) != api.CodeHeld {
					t.Fatal(err)
				}
			}
			if c.before != nil {
				hold(nil, c.before(w)...)
			}
			hold(c.sent, api.Op{Kind: api.OpDelete, ID: w.x.ID, Base: w.f.Rev})
			if c.meanwhile != nil {
				c.meanwhile(w)
			}
			holds, err := ann.Holds(t.Context())
			must(err)
			_, err = apitest.Settle(t.Context(), ann, holds[0].ID, true)
			must(err)
			for a, req := range held {
				done, err := bot.Commit(t.Context(), req)
				must(err)
				a.Result, a.End = &done, rec.now()
			}
			report, err := Check(t.Context(), ann, rec)
			must(err)
			if got := strings.Join(report.Violations, "\n"); (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// tired does not answer the first few reads.
type tired struct {
	api.Drive
	left atomic.Int32
}

func (d *tired) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	if d.left.Add(-1) >= 0 {
		return api.Manifest{}, api.Errorf(api.CodeUnavailable, "Cannot reach the server.")
	}
	return d.Drive.Manifest(ctx, id, rev)
}

func TestCheckerWaitsForAServer(t *testing.T) {
	d := &tired{Drive: apitest.NewMem("chaos").Open(apitest.Grant{Actor: api.Actor{User: "u1", Label: "ann"}})}
	if _, err := d.Commit(t.Context(), api.CommitRequest{Key: "k", Ops: []api.Op{put("f", 0)}}); err != nil {
		t.Fatal(err)
	}
	d.left.Store(3)
	report, err := Check(t.Context(), d, &Record{})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range report.Violations {
		if strings.Contains(v, "cannot be read") {
			t.Error(v)
		}
	}
	if d.left.Load() >= 0 {
		t.Error("nothing was read")
	}
}

// A folder can be deleted after a folder above it moved: nothing in it changed.
func TestCheckerOnADeleteBelowAMove(t *testing.T) {
	d := apitest.NewMem("chaos").Open(apitest.Grant{Actor: api.Actor{User: "u1", Label: "ann"}})
	rec, n := &Record{}, 0
	do := func(op api.Op) api.Entry {
		t.Helper()
		n++
		key := fmt.Sprint("ann", n)
		a := &Attempt{Client: "ann", Req: api.CommitRequest{Key: key, Message: key, Ops: []api.Op{op}}, Bodies: make([][]byte, 1)}
		if op.Kind == api.OpPut {
			a.Bodies[0] = op.Content.Inline
		}
		rec.begin(a)
		done, err := d.Commit(t.Context(), a.Req)
		if err != nil {
			t.Fatal(err)
		}
		a.Result, a.End = &done, rec.now()
		return done.Results[0].Entry
	}
	f := do(put("x/deep/f", 0))
	x, err := d.Stat(t.Context(), "x")
	if err != nil {
		t.Fatal(err)
	}
	do(api.Op{Kind: api.OpMove, ID: x.ID, Base: x.Rev, To: "y"})
	do(api.Op{Kind: api.OpDelete, ID: f.Parent, Base: f.Rev})
	report, err := Check(t.Context(), d, rec)
	if err != nil || len(report.Violations) > 0 {
		t.Fatal(report.Violations, err)
	}
}

func put(p string, base int64) api.Op {
	text := []byte(fmt.Sprintf("%s after %d\n", p, base))
	return api.Op{Kind: api.OpPut, Path: p, Base: base, Content: &api.Content{Size: int64(len(text)), Inline: text}}
}

// A checker nobody saw fail is a guess, so every planted bug must be found.
func TestCheckerFindsPlantedBugs(t *testing.T) {
	for bug, name := range bugs {
		t.Run(bug, func(t *testing.T) {
			t.Parallel()
			other := ""
			for s := range uint64(100) {
				report, _, err := Simulate(t.Context(), newMemory(bug), plan(s))
				if err != nil {
					t.Fatal(err)
				}
				for _, v := range report.Violations {
					if strings.Contains(v, name) {
						t.Logf("seed %d: %s", s, v)
						return
					}
					other = v
				}
			}
			t.Errorf("100 runs did not call it %q, but %q", name, other)
		})
	}
}

func TestSameSeedSameRun(t *testing.T) {
	var traces [2][]string
	for i := range traces {
		_, rec, err := Simulate(t.Context(), newMemory(""), plan(42))
		if err != nil {
			t.Fatal(err)
		}
		traces[i] = rec.Trace()
	}
	if len(traces[0]) < 50 || !slices.Equal(traces[0], traces[1]) {
		t.Fatalf("the runs differ, %d and %d steps", len(traces[0]), len(traces[1]))
	}
}
