package vfs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// splitWire notes what a mount sends, and can lose the answer to its first save.
type splitWire struct {
	api.Drive
	mu        sync.Mutex
	saves     []api.CommitRequest
	settled   int
	withdrawn int
	first     func(api.CommitRequest) // before the first save arrives
	lose      bool                    // answers get lost
	old       bool                    // the drive does not know SplitRuleHold
}

func (d *splitWire) Commit(ctx context.Context, q api.CommitRequest) (api.CommitResult, error) {
	d.mu.Lock()
	first := d.first
	if q.AnswerFor == nil {
		d.saves, d.first = append(d.saves, q), nil
	} else {
		first = nil
	}
	if d.old {
		q.SplitRuleHold = false
	}
	d.mu.Unlock()
	if first != nil {
		first(q)
	}
	res, err := d.Drive.Commit(ctx, q)
	d.mu.Lock()
	defer d.mu.Unlock()
	var e *api.Error
	if w := q.WithdrawIf; w != nil && errors.As(err, &e) && e.Code == api.CodeForbidden && e.Withdrawn == w.Hold {
		d.withdrawn++
	}
	if d.lose {
		return api.CommitResult{}, errDown
	}
	return res, err
}

func (d *splitWire) SettleHold(ctx context.Context, id string, approve bool, mark string) (api.HoldResult, error) {
	d.mu.Lock()
	d.settled++
	d.mu.Unlock()
	return d.Drive.SettleHold(ctx, id, approve, mark)
}

// sent is the paths of each save, with a star if the mount asked to split it.
func (d *splitWire) sent() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, q := range d.saves {
		var paths []string
		for _, op := range q.Ops {
			paths = append(paths, op.Path)
		}
		slices.Sort(paths)
		if q.SplitRuleHold {
			paths = append(paths, "*")
		}
		out = append(out, strings.Join(paths, "+"))
	}
	slices.Sort(out[min(1, len(out)):])
	return strings.Join(out, " ")
}

func splitDrives(t *testing.T) (agent, owner api.Drive) {
	m := apitest.NewMem("team")
	who := actor("ada")
	who.Kind = api.AgentToken
	return m.Open(apitest.Grant{Actor: who}), m.Open(apitest.Grant{Actor: actor("olga"), Owner: true})
}

type splitRig struct {
	*rig
	wire         *splitWire
	agent, owner api.Drive
}

func newSplitRig(t *testing.T, where ...string) *splitRig {
	t.Helper()
	s := &splitRig{}
	s.agent, s.owner = splitDrives(t)
	s.wire = &splitWire{Drive: s.agent}
	s.rig = &rig{t: t, name: "ada", dir: t.TempDir(), drive: &flaky{name: "ada", Drive: s.wire}}
	if where != nil {
		_, err := s.owner.SetRules(bg, api.Rules{Rules: []api.Rule{{ID: "own", What: []api.Act{api.ActCreate}, Where: where, Effect: api.RuleHold}}})
		s.do(err)
	}
	s.open()
	t.Cleanup(func() {
		if s.fs != nil {
			s.fs.Close()
		}
	})
	return s
}

// together saves the files so that they go out in one commit.
func (s *splitRig) together(files ...string) {
	s.t.Helper()
	s.fs.order.Lock()
	defer s.fs.order.Unlock()
	for _, name := range files {
		s.do(s.save(name, name))
	}
	s.push()
}

func (s *splitRig) push() {
	ctx, cancel := context.WithCancel(bg)
	cancel()
	s.fs.Flush(ctx)
}

func (s *splitRig) settle() int {
	ctx, cancel := context.WithTimeout(bg, 3*time.Second)
	defer cancel()
	return s.fs.Flush(ctx)
}

// holds is the id of what waits, by its paths.
func (s *splitRig) holds() map[string]string {
	s.t.Helper()
	list, err := s.owner.Holds(bg)
	s.do(err)
	out := map[string]string{}
	for _, h := range list {
		slices.Sort(h.Paths)
		out[strings.Join(h.Paths, "+")] = h.ID
	}
	if len(out) != len(list) {
		s.t.Fatalf("asked twice for the same: %+v", list)
	}
	return out
}

func (s *splitRig) files() string {
	s.t.Helper()
	page, err := s.owner.List(bg, api.ListOptions{Recursive: true})
	s.do(err)
	var out []string
	for _, e := range page.Entries {
		out = append(out, e.Path)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func (s *splitRig) approve(id string) {
	s.t.Helper()
	_, err := apitest.Settle(bg, s.owner, id, true)
	s.do(err)
	s.fs.checkHeld(bg)
}

func (s *splitRig) check(what, got, want string) {
	s.t.Helper()
	if got != want {
		s.t.Fatalf("%s: %q, want %q", what, got, want)
	}
}

// Two new files that wait get a hold each, so one can be taken back alone.
func TestNewFilesAskSeparately(t *testing.T) {
	t.Parallel()
	s := newSplitRig(t, "drop.txt", "keep.txt")
	s.together("drop.txt", "keep.txt")
	if left := s.settle(); left != 2 {
		t.Fatalf("%d left", left)
	}
	s.check("sent", s.wire.sent(), "drop.txt+keep.txt+* drop.txt keep.txt")
	before := s.holds()
	if len(before) != 2 || before["drop.txt"] == "" || before["keep.txt"] == "" || s.wire.settled != 0 {
		t.Fatalf("holds %v, settled %d", before, s.wire.settled)
	}
	s.do(s.remove("drop.txt"))
	if left := s.settle(); left != 1 {
		t.Fatalf("%d left after the delete", left)
	}
	equal(t, "holds", s.holds(), map[string]string{"keep.txt": before["keep.txt"]})
	s.approve(before["keep.txt"])
	s.flush()
	s.check("drive", s.files(), "keep.txt")
	equal(t, "mount", s.tree(), map[string]string{"keep.txt": "keep.txt"})
}

// Someone else can wait for the same files in one hold. It stays theirs.
func TestSplitLeavesSharedHold(t *testing.T) {
	t.Parallel()
	s := newSplitRig(t, "drop.txt", "keep.txt")
	ask := func(ops []api.Op) api.CommitRequest {
		q := api.CommitRequest{Key: api.NewKey(), Session: "other", Ops: ops}
		if _, err := s.agent.Commit(bg, q); api.CodeOf(err) != api.CodeHeld {
			t.Errorf("the other save: %v", err)
		}
		return q
	}
	waits := func(q api.CommitRequest, id string) {
		t.Helper()
		hash, err := q.RequestHash()
		s.do(err)
		_, err = s.agent.Commit(bg, api.CommitRequest{Key: q.Key, AnswerFor: hash[:]})
		var held *api.Error
		if !errors.As(err, &held) || held.Hold != id || held.Code != api.CodeHeld {
			t.Fatalf("the other save lost its hold %s: %v", id, err)
		}
	}
	var pair, single api.CommitRequest
	s.wire.first = func(q api.CommitRequest) { pair = ask(q.Ops) }
	s.together("drop.txt", "keep.txt")
	if left := s.settle(); left != 2 {
		t.Fatalf("%d left", left)
	}
	before := s.holds()
	if len(before) != 3 {
		t.Fatalf("holds %v", before)
	}
	waits(pair, before["drop.txt+keep.txt"])
	for _, q := range s.wire.saves[1:] {
		if q.Ops[0].Path == "drop.txt" {
			single = ask(q.Ops)
		}
	}
	waits(single, before["drop.txt"])
	s.do(s.remove("drop.txt"))
	s.settle()
	equal(t, "holds", s.holds(), before)
	waits(pair, before["drop.txt+keep.txt"])
	waits(single, before["drop.txt"])
	if s.wire.settled != 0 {
		t.Fatalf("settled %d holds", s.wire.settled)
	}
}

// The first answer is lost, and then one of the two files is deleted here.
func TestSplitAnswerLost(t *testing.T) {
	t.Parallel()
	for _, reopen := range []bool{false, true} {
		for _, c := range []struct {
			name      string
			held, old bool
		}{{"held", true, false}, {"applied", false, false}, {"applied, older drive", false, true}} {
			t.Run(c.name+map[bool]string{true: ", reopened"}[reopen], func(t *testing.T) {
				var where []string
				if c.held {
					where = []string{"drop.txt", "keep.txt"}
				}
				s := newSplitRig(t, where...)
				s.wire.old, s.wire.lose = c.old, true
				s.together("drop.txt", "keep.txt")
				s.waitFor("save", func() bool { return s.wire.sent() != "" })
				s.do(s.remove("drop.txt"))
				if reopen {
					s.crash()
				}
				s.wire.mu.Lock()
				s.wire.lose = false
				s.wire.mu.Unlock()
				if reopen {
					s.open()
					s.waitFor("news", s.fs.current.Load)
				}
				left, want := s.settle(), map[string]string{}
				if c.held {
					want["keep.txt"] = s.holds()["keep.txt"]
				}
				if left != len(want) {
					t.Fatalf("%d left, sent %s", left, s.wire.sent())
				}
				equal(t, "holds", s.holds(), want)
				if c.held {
					s.approve(want["keep.txt"])
					s.flush()
				}
				s.check("drive", s.files(), "keep.txt")
				equal(t, "mount", s.tree(), map[string]string{"keep.txt": "keep.txt"})
			})
		}
	}
}

// What no rule holds goes out as before, and so does what belongs together.
func TestSplitOnlyNewFiles(t *testing.T) {
	t.Parallel()
	s := newSplitRig(t)
	s.together("a.txt", "b.txt", "c.txt")
	s.flush()
	s.check("no rule", s.wire.sent(), "a.txt+b.txt+c.txt+*")
	info, err := s.owner.Info(bg)
	s.do(err)
	if info.Seq != 1 {
		t.Fatalf("took %d commits", info.Seq)
	}

	s = newSplitRig(t, "CLAUDE.md")
	s.together("a.txt", "CLAUDE.md", "b.txt")
	if left := s.settle(); left != 1 {
		t.Fatalf("%d left", left)
	}
	s.check("drive", s.files(), "a.txt b.txt")
	if got := s.holds(); len(got) != 1 || got["CLAUDE.md"] == "" {
		t.Fatalf("holds %v", got)
	}

	s = newSplitRig(t, "none.txt")
	s.together("doc.txt")
	s.flush()
	s.fs.order.Lock()
	s.do(s.save("doc.txt.tmp", "new"))
	s.do(s.move("doc.txt.tmp", "doc.txt"))
	s.do(s.mkdir("box"))
	s.do(s.save("box/in.txt", "in"))
	s.push()
	s.fs.order.Unlock()
	s.flush()
	if got := s.wire.sent(); strings.Contains(got, "*") {
		t.Fatalf("asked to split %s", got)
	}
	s.check("drive", s.files(), "box box/in.txt doc.txt")
}

// An older drive makes one hold. The mount still ends up with one for each file.
func TestSplitOlderDrive(t *testing.T) {
	t.Parallel()
	s := newSplitRig(t, "drop.txt", "keep.txt")
	s.wire.old = true
	s.together("drop.txt", "keep.txt")
	if left := s.settle(); left != 2 {
		t.Fatalf("%d left", left)
	}
	if got := s.holds(); len(got) != 2 || got["drop.txt"] == "" || got["keep.txt"] == "" {
		t.Fatalf("holds %v", got)
	}
}
