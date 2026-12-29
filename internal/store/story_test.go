package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/gitio"
	"github.com/bonito-labs/drive/internal/names"
)

// folderReader opens a drive with the folder p/g as its owner and as someone who sees
// only that folder.
func folderReader(t *testing.T) (all, in *Drive) {
	t.Helper()
	open := suite(fresh(t))
	all = open(t, fzGrants[fzFull]).(*Drive)
	commitPaths(t, all, api.Op{Kind: api.OpMkdir, Path: fzGrant})
	return all, open(t, fzGrants[fzScoped]).(*Drive)
}

// commitPaths commits ops that name entries by their path before the commit, or by the
// path that an earlier op gave them.
func commitPaths(t *testing.T, d *Drive, ops ...api.Op) int64 {
	t.Helper()
	revs := map[string]int64{}
	for i := range ops {
		op := &ops[i]
		if op.Kind == api.OpMkdir || op.Kind == api.OpRestore {
			continue
		}
		rev, known := revs[op.Path]
		if e, err := d.Stat(bg, op.Path); err == nil && !known {
			rev = e.Rev
		}
		if op.Kind == api.OpMove {
			for _, e := range treeAt(t, d, 0) {
				if below, ok := strings.CutPrefix(e.Path, op.Path+"/"); ok {
					revs[op.To+"/"+below] = e.Rev
				}
			}
			revs[op.To], revs[op.Path] = rev, 0
		}
		op.Base = rev
	}
	res, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
	if err != nil {
		t.Fatal(err)
	}
	return res.Seq
}

func treeAt(t *testing.T, d api.Drive, asOf int64) (all []api.Entry) {
	t.Helper()
	opt := api.ListOptions{Recursive: true, AsOf: asOf}
	for {
		page, err := d.List(bg, opt)
		if err != nil {
			t.Fatalf("list as of %d: %v", asOf, err)
		}
		if all = append(all, page.Entries...); page.Cursor == "" {
			return all
		}
		opt.Cursor = page.Cursor
	}
}

func feedAfter(t *testing.T, d api.Drive, after int64) []api.Change {
	t.Helper()
	page, err := d.Changes(bg, after, 0)
	if err != nil || page.More {
		t.Fatal(page.More, err)
	}
	return page.Changes
}

func brief(changes []api.Change) (out []string) {
	for _, c := range changes {
		s := string(c.Kind) + " " + c.Entry.Path
		if c.From != "" {
			s += " from " + c.From
		}
		if c.Entry.Kind == api.File {
			s += fmt.Sprintf(" (%d)", c.Entry.Size)
		}
		out = append(out, s)
	}
	return out
}

// Someone limited to p/g learns of a commit by where each entry was before and
// after all of it, not by the paths between two moves.
func TestLimitedReaderAndCommitsThatMoveFolders(t *testing.T) {
	t.Parallel()
	put := func(p, s string) api.Op { return fzPut(p, s, 0) }
	mv := func(p, to string) api.Op { return api.Op{Kind: api.OpMove, Path: p, To: to} }
	rm := func(p string) api.Op { return api.Op{Kind: api.OpDelete, Path: p} }
	secret := put("q/secret", "secret")
	for _, c := range []struct {
		name       string
		first, ops []api.Op
		want       []string
	}{
		{"a secret made where the folder goes", nil,
			[]api.Op{secret, mv("q", "r"), mv("p/g", "q")}, []string{"move q from p/g"}},
		{"a secret edited where the folder goes", []api.Op{secret},
			[]api.Op{put("q/secret", "secrets"), mv("q", "r"), mv("p/g", "q")}, []string{"move q from p/g"}},
		{"a secret deleted where the folder was", []api.Op{secret},
			[]api.Op{mv("p/g", "x"), mv("q", "p/g"), rm("p/g/secret")}, []string{"move x from p/g"}},
		{"a secret made and deleted where the folder goes", nil,
			[]api.Op{secret, rm("q/secret"), rm("q"), mv("p/g", "q")}, []string{"move q from p/g"}},
		{"a secret that passes through", []api.Op{secret},
			[]api.Op{mv("q/secret", "p/g/secret"), put("p/g/secret", "secrets"), mv("p/g/secret", "q/other")}, nil},
		{"a file made, then a folder above moves", nil,
			[]api.Op{put("p/g/new", "new"), mv("p", "r")}, []string{"put p/g/new (3)", "move r/g from p/g"}},
		{"a folder above moves, then a file is deleted", nil,
			[]api.Op{mv("p", "r"), rm("r/g/a")}, []string{"move r/g from p/g", "delete r/g/a (1)"}},
		{"a folder above moves, then a file is edited", nil,
			[]api.Op{mv("p", "r"), put("r/g/a", "22")}, []string{"move r/g from p/g", "put r/g/a (2)"}},
		{"a file made and deleted inside", nil,
			[]api.Op{put("p/g/new", "new"), rm("p/g/new")}, []string{"put p/g/new (3)", "delete p/g/new (3)"}},
		{"a file moves in and gets its name there", []api.Op{secret},
			[]api.Op{mv("q/secret", "p/g/secret"), put("p/g/secret", "22"), mv("p/g/secret", "p/g/b")}, []string{"restore p/g/b (2)"}},
		{"a folder is made elsewhere and moves in with a file", nil,
			[]api.Op{put("q/b/new", "new"), mv("q/b", "p/g/b")}, []string{"restore p/g/b"}},
		{"a folder leaves, comes back and lets another go", []api.Op{put("p/g/b/c/d", "4")},
			[]api.Op{mv("p/g/b", "q"), mv("q", "p/g/b"), mv("p/g/b/c", "p/g/c")}, []string{"delete p/g/b", "restore p/g/b", "restore p/g/c"}},
		{"a file moves to a folder that ends elsewhere", []api.Op{put("p/g/b/c/d", "4")},
			[]api.Op{mv("p/g/b/c", "p/g/c"), mv("p/g/a", "p/g/c/a"), mv("p/g/c", "q")}, []string{"delete p/g/a (1)", "delete p/g/b/c"}},
		{"a file moves out and is edited there", nil,
			[]api.Op{mv("p/g/a", "q/secret"), put("q/secret", "secrets")}, []string{"delete p/g/a (1)"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			all, in := folderReader(t)
			seq := commitPaths(t, all, put("p/g/a", "1"))
			if len(c.first) > 0 {
				seq = commitPaths(t, all, c.first...)
			}
			last := commitPaths(t, all, c.ops...)
			changes := feedAfter(t, in, seq)
			got := brief(changes)
			if !slices.Equal(got, c.want) {
				t.Errorf("told %q, want %q", got, c.want)
			}
			page, err := in.History(bg, api.HistoryOptions{})
			if err != nil {
				t.Fatal(err)
			}
			slices.Reverse(page.Changes)
			page.Changes = slices.DeleteFunc(page.Changes, func(c api.Change) bool { return c.Seq <= seq })
			if a, b := asJSON(t, changes), asJSON(t, page.Changes); a != b {
				t.Errorf("changes %s\nhistory %s", a, b)
			}
			if _, err := in.CommitAt(bg, last); (err == nil) != (len(c.want) > 0) {
				t.Errorf("CommitAt: %v", err)
			}
			trash, err := in.List(bg, api.ListOptions{Deleted: true})
			if err != nil {
				t.Fatal(err)
			}
			if s := asJSON(t, trash); strings.Contains(s, "secret") {
				t.Errorf("the trash tells %s", s)
			}
		})
	}
}

// A draft of a folder shows also its owner only that folder. The feed there has
// every change to it, also of a file made before a folder above it moved.
func TestDraftOfAFolderThatMovesWithTheOneAbove(t *testing.T) {
	t.Parallel()
	s, a, d := owned(t, t.TempDir(), time.Now)
	defer s.Close()
	all := d.(*Drive)
	commitPaths(t, all, fzPut("p/g/a", "1", 0))
	info, err := all.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	draft, err := a.CreateDraft(bg, info.ID, api.DraftRequest{Name: "x", Folder: "p/g"})
	if err != nil {
		t.Fatal(err)
	}
	in, err := a.Open(bg, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	commitPaths(t, in.(*Drive), fzPut("p/g/mine", "mine", 0))
	top, err := in.Stat(bg, "p/g")
	if err != nil {
		t.Fatal(err)
	}
	was, err := in.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	have := follow(top.ID, treeAt(t, in, 0))
	first := treeAt(t, in, 1)
	commitPaths(t, all, fzPut("p/g/new", "new", 0), fzPut("p/secret", "secret", 0), api.Op{Kind: api.OpMove, Path: "p", To: "q"})
	if _, err := a.UpdateDraft(bg, draft.ID); err != nil {
		t.Fatal(err)
	}
	changes := feedAfter(t, in, was.Seq)
	have.apply(t, in, changes)
	if got, want := have.show(), shown(treeAt(t, in, 0)); got != want {
		t.Errorf("replayed %s\nlisted %s\ntold %q", got, want, brief(changes))
	}
	if s := asJSON(t, changes); strings.Contains(s, "secret") {
		t.Errorf("the feed tells %s", s)
	}

	// A draft made after that shows the commit on the drive itself.
	if draft, err = a.CreateDraft(bg, info.ID, api.DraftRequest{Name: "y", Folder: "q/g"}); err != nil {
		t.Fatal(err)
	}
	if in, err = a.Open(bg, draft.ID); err != nil {
		t.Fatal(err)
	}
	have, changes = follow(top.ID, first), feedAfter(t, in, 1)
	have.apply(t, in, changes)
	if got, want := have.show(), shown(treeAt(t, in, 0)); got != want {
		t.Errorf("replayed %s\nlisted %s\ntold %q", got, want, brief(changes))
	}
}

// narrowedTo is what a token that d made for a folder in its own sees, and what a
// draft of that folder shows d.
func narrowedTo(t *testing.T, d *Drive, folder string) []*Drive {
	t.Helper()
	made, err := d.by.CreateToken(bg, api.TokenRequest{Label: "narrow", Kind: api.AgentToken, Grants: []api.Grant{{Drive: d.id, Folder: folder}}})
	must(t, err)
	by, err := d.s.Account(made.Secret, "")
	must(t, err)
	token, err := by.Open(bg, d.id)
	must(t, err)
	draft, err := d.by.CreateDraft(bg, d.id, api.DraftRequest{Name: api.NewKey(), Folder: folder})
	must(t, err)
	drafted, err := d.by.Open(bg, draft.ID)
	must(t, err)
	return []*Drive{token.(*Drive), drafted.(*Drive)}
}

// What a folder was called before it came into the caller's is not for a token
// or a draft of just that folder either.
func TestPastOfAFolderThatCameIn(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	say := func(message string, op api.Op) {
		t.Helper()
		e, err := all.Stat(bg, op.Path)
		must(t, err)
		op.Base = e.Rev
		_, err = all.Commit(bg, api.CommitRequest{Key: api.NewKey(), Message: message, Ops: []api.Op{op}})
		must(t, err)
	}
	commitPaths(t, all, fzPut("hr/x/list", "names", 0))
	say("we fire Kim", api.Op{Kind: api.OpMove, Path: "hr/x", To: "hr/layoffs-kim"})
	seq := feedAfter(t, all, 0)
	say("done", api.Op{Kind: api.OpMove, Path: "hr/layoffs-kim", To: "p/g/public"})
	for _, d := range narrowedTo(t, in, "p/g/public") {
		history, err := d.History(bg, api.HistoryOptions{})
		must(t, err)
		if s := asJSON(t, []any{feedAfter(t, d, 0), history}); regexp.MustCompile(`(?i)kim|hr/`).MatchString(s) {
			t.Errorf("told %s", s)
		}
		if _, err := d.CommitAt(bg, seq[len(seq)-1].Seq); api.CodeOf(err) != api.CodeNotFound {
			t.Errorf("CommitAt: %v", err)
		}
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// follower is what a client makes of the feed, by the ids in it.
type follower struct {
	top string // the caller's folder
	has map[string]api.Entry
}

func follow(top string, all []api.Entry) follower {
	r := follower{top, map[string]api.Entry{}}
	for _, e := range all {
		r.has[e.ID] = e
	}
	return r
}

func (r follower) path(id string) string {
	e := r.has[id]
	if id == r.top || e.ID == "" {
		return e.Path
	}
	return r.path(e.Parent) + "/" + e.Name
}

func (r follower) apply(t *testing.T, d api.Drive, changes []api.Change) {
	t.Helper()
	var drop func(id string)
	drop = func(id string) {
		delete(r.has, id)
		for _, e := range r.has {
			if e.Parent == id && e.ID != r.top {
				drop(e.ID)
			}
		}
	}
	for _, c := range changes {
		if c.Kind == api.OpDelete {
			drop(c.Entry.ID)
		} else {
			r.has[c.Entry.ID] = c.Entry
		}
	}
	// What is in a folder that came back is listed as the commit left it, those
	// first that are in no other one.
	for again := true; again; {
		again = false
		for i, c := range changes {
			e, ok := r.has[c.Entry.ID]
			path := r.path(e.ID)
			if !ok || c.Kind != api.OpRestore || e.Kind != api.Folder || path[0] == '/' {
				continue
			}
			changes, again = slices.Delete(slices.Clone(changes), i, i+1), true
			page, err := d.List(bg, api.ListOptions{Folder: path, Recursive: true, AsOf: c.Seq})
			if err != nil {
				t.Errorf("list %q as of %d: %v", path, c.Seq, err)
			}
			for _, e := range page.Entries {
				r.has[e.ID] = e
			}
			break
		}
	}
}

func (r follower) show() string {
	var all []api.Entry
	for id, e := range r.has {
		e.Path = r.path(id)
		all = append(all, e)
	}
	return shown(all)
}
func shown(all []api.Entry) string {
	var out []string
	for _, e := range all {
		out = append(out, fmt.Sprintf("\n%s %s %.8s", e.Path, e.ID, e.CID))
	}
	slices.Sort(out)
	return strings.Join(out, "")
}

// A mess is a drive of which a test keeps the tree through one commit.
type mess struct {
	rng   *rand.Rand
	nodes []*messNode
	n     int // names used
}

type messNode struct {
	id, name string
	key      string // the id, or the first name of one that is new
	up       *messNode
	folder   bool
	dead     bool
	rev      int64
}

func (n *messNode) path() string {
	if n.up == nil {
		return n.name
	}
	return n.up.path() + "/" + n.name
}

func (n *messNode) in(top *messNode) bool {
	for ; n != nil; n = n.up {
		if n == top {
			return true
		}
	}
	return false
}

func (m *mess) read(all []api.Entry) {
	m.nodes = nil
	at := map[string]*messNode{}
	slices.SortFunc(all, func(a, b api.Entry) int { return strings.Compare(a.Path, b.Path) })
	for _, e := range all {
		n := &messNode{id: e.ID, key: e.ID, name: e.Name, up: at[e.Parent], folder: e.Kind == api.Folder, rev: e.Rev}
		at[e.ID], m.nodes = n, append(m.nodes, n)
	}
}

// name is one that nothing had before.
func (m *mess) name() string {
	m.n++
	return fmt.Sprintf("n%dx", m.n)
}

func (m *mess) pick(ok func(n *messNode) bool) *messNode {
	var some []*messNode
	for _, n := range m.nodes {
		alive := true
		for up := n; up != nil; up = up.up {
			alive = alive && !up.dead
		}
		if alive && ok(n) {
			some = append(some, n)
		}
	}
	if len(some) == 0 {
		return nil
	}
	return some[m.rng.IntN(len(some))]
}

// ops makes a few steps of one commit: mostly moves of folders and swaps, and
// changes in what is being moved. top is the caller's folder, and named has the
// names and hashes that entries got while they were in it.
func (m *mess) ops(top string, seq int64) (ops []api.Op, named map[string][]string) {
	named = map[string][]string{}
	var g *messNode
	for _, n := range m.nodes {
		if n.id == top {
			g = n
		}
	}
	folder := func(n *messNode) bool { return n.folder }
	note := func(n *messNode, token string) {
		if n.in(g) {
			named[n.key] = append(named[n.key], token)
		}
	}
	move := func(n, up *messNode, name string) {
		op := api.Op{Kind: api.OpMove, Path: n.path(), Base: n.rev}
		n.up, n.name = up, name
		op.To = n.path()
		ops = append(ops, op)
		note(n, name)
	}
	put := func(n *messNode) {
		text := fmt.Sprintf("%s in %d", m.name(), len(ops))
		ops = append(ops, fzPut(n.path(), text, n.rev))
		note(n, api.HashBlock([]byte(text)))
	}
	for range 1 + m.rng.IntN(5) {
		// Half of the time close to the caller's folder.
		near := func(ok func(n *messNode) bool) *messNode {
			if n := m.pick(func(n *messNode) bool { return ok(n) && (n.in(g) || g.in(n)) }); n != nil && m.rng.IntN(2) == 0 {
				return n
			}
			return m.pick(ok)
		}
		switch k := m.rng.IntN(12); {
		case k < 3: // new
			n := &messNode{name: m.name(), up: near(folder), folder: m.rng.IntN(3) == 0}
			n.key = n.name
			note(n, n.name)
			if m.nodes = append(m.nodes, n); n.folder {
				ops = append(ops, api.Op{Kind: api.OpMkdir, Path: n.path()})
			} else {
				put(n)
			}
		case k < 5: // edit
			if n := near(func(n *messNode) bool { return !n.folder }); n != nil {
				put(n)
			}
		case k < 8: // move
			n := near(func(*messNode) bool { return true })
			up := near(func(up *messNode) bool { return up.folder && !up.in(n) })
			if up != nil || n.folder {
				move(n, up, m.name())
			}
		case k < 10: // swap
			a := near(folder)
			if b := m.pick(func(b *messNode) bool { return b.folder && !b.in(a) && !a.in(b) }); b != nil {
				up, name, bup, bname := a.up, a.name, b.up, b.name
				move(a, nil, m.name())
				move(b, up, name)
				move(a, bup, bname)
			}
		default: // delete
			if n := near(func(n *messNode) bool { return n.id != "" && !g.in(n) }); n != nil {
				op := api.Op{Kind: api.OpDelete, Path: n.path(), Base: n.rev}
				if n.folder {
					op.Base = seq
				}
				ops, n.dead = append(ops, op), true
			}
		}
	}
	return ops, named
}

var messTokens = regexp.MustCompile(`\bn\d+x\b|[0-9a-f]{64}`)

// Folders move, swap and nest in one commit with other changes. Then the feed of
// someone limited to one of them, replayed from any seq, gives what they list,
// and no answer has a name or a hash of what was outside before and after.
func TestLimitedReaderInRandomCommits(t *testing.T) {
	t.Parallel()
	commits, refused, changes := 0, 0, 0
	fzSeeds(t, 12, func(seed uint64) bool {
		m := &mess{rng: rand.New(rand.NewPCG(seed, 5))}
		all, outer := folderReader(t)
		g, err := all.Stat(bg, fzGrant)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{"a", "a/b", "c", "p/d", "p/g/e", "p/g/e/f", "p/g/h"} {
			commitPaths(t, all, api.Op{Kind: api.OpMkdir, Path: p}, fzPut(p+"/"+m.name(), m.name(), 0))
		}
		type state struct {
			seq     int64
			all, in []api.Entry
			named   map[string][]string
			ops     []api.Op
		}
		look := func(seq int64) state {
			return state{seq: seq, all: treeAt(t, all, seq)}
		}
		info, err := all.Info(bg)
		if err != nil {
			t.Fatal(err)
		}
		states := []state{look(info.Seq)}
		for range 14 {
			was := states[len(states)-1]
			m.read(slices.Clone(was.all))
			ops, named := m.ops(g.ID, was.seq)
			if m.rng.IntN(4) == 0 {
				if page, err := all.List(bg, api.ListOptions{Deleted: true}); err != nil {
					t.Fatal(err)
				} else if len(page.Entries) > 0 {
					e := page.Entries[m.rng.IntN(len(page.Entries))]
					ops = append(ops, api.Op{Kind: api.OpRestore, ID: e.ID, Base: e.Rev})
				}
			}
			res, err := all.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
			if err != nil {
				refused++
				continue
			}
			if res.Seq == was.seq {
				continue
			}
			commits++
			s := look(res.Seq)
			s.ops, s.named = ops, named
			states = append(states, s)
		}
		// reader checks what someone sees who is limited to the first of these folders,
		// while that is inside the others.
		reader := func(in *Drive, tops ...string) bool {
			info, err := in.Info(bg)
			must(t, err)
			for i := range states {
				s := &states[i]
				s.in = nil
				at := map[string]string{}
				for _, e := range s.all {
					at[e.ID] = e.Path
				}
				for _, e := range s.all {
					if !slices.ContainsFunc(tops, func(id string) bool { return at[id] == "" || !names.Within(e.Path, at[id]) }) &&
						!slices.ContainsFunc(tops, func(id string) bool { return !names.Within(at[tops[0]], at[id]) }) {
						s.in = append(s.in, e)
					}
				}
			}
			fail := func(s state, format string, args ...any) bool {
				t.Errorf("seed %d, commit %d, for %s in %s: %s\nops %s", seed, s.seq, info.Prefix, tops, fmt.Sprintf(format, args...), asJSON(t, s.ops))
				return false
			}

			// What the caller may know of each commit, and of all.
			feed, start := map[int64][]api.Change{}, states[0].seq
			for _, c := range feedAfter(t, in, start) {
				feed[c.Seq] = append(feed[c.Seq], c)
				changes++
			}
			ever, everKnown := map[string]bool{}, map[string]bool{}
			know := func(known map[string]bool, all []api.Entry) {
				for _, e := range all {
					for _, s := range append(strings.Split(e.Path, "/"), e.CID) {
						known[s] = true
					}
				}
			}
			know(everKnown, states[0].in)
			for _, e := range states[0].in {
				ever[e.ID] = true
			}
			for i := range states {
				s := &states[i]
				if got := shown(treeAt(t, in, s.seq)); got != shown(s.in) {
					return fail(*s, "lists %s\nbut there is %s", got, shown(s.in))
				}
				if i == 0 {
					continue
				}
				was := states[i-1]
				known, ids := map[string]bool{}, map[string]bool{}
				know(known, was.in)
				know(known, s.in)
				for _, e := range slices.Concat(was.in, s.in) {
					ids[e.ID] = true
					for _, token := range s.named[e.ID] {
						known[token] = true
					}
				}
				for name := range known {
					everKnown[name] = true
				}
				for id := range ids {
					ever[id] = true
				}
				for _, c := range feed[s.seq] {
					is := slices.ContainsFunc(s.all, func(e api.Entry) bool { return e.ID == c.Entry.ID })
					for _, made := range s.named { // also what came and went inside
						if slices.Contains(made, c.Entry.Name) && (!is || ids[c.Entry.ID]) {
							ids[c.Entry.ID], ever[c.Entry.ID] = true, true
							for _, token := range made {
								known[token], everKnown[token] = true, true
							}
						}
					}
					if !ids[c.Entry.ID] {
						return fail(*s, "tells of %s, which is outside before and after", asJSON(t, c))
					}
					for _, token := range messTokens.FindAllString(asJSON(t, c), -1) {
						if !known[token] {
							return fail(*s, "%s in %s is of something outside", token, asJSON(t, c))
						}
					}
				}
				if _, err := in.CommitAt(bg, s.seq); (err == nil) != (len(feed[s.seq]) > 0) {
					return fail(*s, "CommitAt %v, but %d changes", err, len(feed[s.seq]))
				}
			}

			// The feed from every seq on.
			for i, from := range states {
				have := follow(tops[0], from.in)
				for _, s := range states[i+1:] {
					have.apply(t, in, feed[s.seq])
					if t.Failed() {
						return fail(s, "told %q", brief(feed[s.seq]))
					}
					if got := have.show(); got != shown(s.in) {
						return fail(s, "from %d the feed gives %s\nbut there is %s\ntold %q", from.seq, got, shown(s.in), brief(feed[s.seq]))
					}
				}
				if a, b := asJSON(t, feedAfter(t, in, from.seq)), asJSON(t, flat(feed, from.seq)); a != b {
					return fail(from, "Changes from here give %s\nnot %s", a, b)
				}
			}

			// Everything else that tells what was changed.
			last := states[len(states)-1]
			history, err := in.History(bg, api.HistoryOptions{Limit: 1000})
			if err != nil {
				t.Fatal(err)
			}
			back := slices.Clone(history.Changes)
			slices.Reverse(back)
			back = slices.DeleteFunc(back, func(c api.Change) bool { return c.Seq <= start })
			if a, b := asJSON(t, back), asJSON(t, flat(feed, start)); a != b {
				return fail(last, "history gives %s\nnot %s", a, b)
			}
			trash, err := in.List(bg, api.ListOptions{Deleted: true})
			if err != nil {
				t.Fatal(err)
			}
			recent, err := in.RecentFiles(bg, "", "")
			if err != nil {
				t.Fatal(err)
			}
			answers := []any{history, trash, recent}
			every := map[string]bool{}
			for _, s := range states {
				for _, e := range s.all {
					every[e.ID] = true
				}
			}
			for id := range every {
				of, err := in.History(bg, api.HistoryOptions{ID: id})
				if err == nil && len(of.Changes) > 0 && !ever[id] {
					return fail(last, "history of %s, which never was inside: %s", id, asJSON(t, of))
				}
				own := slices.DeleteFunc(slices.Clone(history.Changes), func(c api.Change) bool { return c.Entry.ID != id })
				if err == nil && asJSON(t, of.Changes) != asJSON(t, own) {
					return fail(last, "history of %s gives %s\nnot %s", id, asJSON(t, of.Changes), asJSON(t, own))
				}
				answers = append(answers, of)
				e, err := in.StatID(bg, id)
				if err == nil && !ever[id] {
					return fail(last, "%s never was inside, but is %s", id, asJSON(t, e))
				}
				answers = append(answers, e)
			}
			for _, e := range trash.Entries {
				if !ever[e.ID] {
					return fail(last, "the trash has %s, which never was inside", asJSON(t, e))
				}
			}
			for _, a := range answers {
				for _, token := range messTokens.FindAllString(asJSON(t, a), -1) {
					if !everKnown[token] {
						return fail(last, "%s in %s is of something outside", token, asJSON(t, a))
					}
				}
			}
			return true
		}
		if !reader(outer, g.ID) {
			return false
		}
		// Folders that are in the shared one now, wherever they came from.
		var inner []api.Entry
		for _, e := range treeAt(t, outer, 0) {
			if e.Kind == api.Folder && e.ID != g.ID {
				inner = append(inner, e)
			}
		}
		m.rng.Shuffle(len(inner), func(i, j int) { inner[i], inner[j] = inner[j], inner[i] })
		for _, e := range inner[:min(2, len(inner))] {
			for _, in := range narrowedTo(t, outer, e.Path) {
				if !reader(in, e.ID, g.ID) {
					return false
				}
			}
		}
		return true
	})
	t.Logf("%d commits, %d refused, %d changes told", commits, refused, changes)
}

// flat is the feed after a seq.
func flat(feed map[int64][]api.Change, after int64) []api.Change {
	out := []api.Change{}
	for _, changes := range feed {
		for _, c := range changes {
			if c.Seq > after {
				out = append(out, c)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b api.Change) int { return int(a.Seq - b.Seq) })
	return out
}

// ending ends after its error has been asked for so many times.
type ending struct {
	context.Context
	asked, after int
}

func (c *ending) Err() error {
	if c.asked++; c.asked > c.after {
		return context.Canceled
	}
	return nil
}

// A commit that is too much to tell someone limited to a folder only makes them
// list it again, and nobody works on it who is not waited for.
func TestStoryOfACommitThatIsTooMuch(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	commit := func(ops ...api.Op) int64 {
		t.Helper()
		res, err := all.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
		must(t, err)
		return res.Seq
	}
	at := func(p string) api.Entry {
		t.Helper()
		e, err := all.Stat(bg, p)
		must(t, err)
		return e
	}
	deep := "p/g" + strings.Repeat("/a", 1896)
	commit(fzPut(deep+"/old", "1", 0), fzPut("p/g/b/c", "2", 0), fzPut("q/c0/seed", "3", 0))
	info, err := all.Info(bg)
	must(t, err)
	after := info.Seq
	have := map[string]string{} // what an earlier export left in git
	for _, e := range treeAt(t, in, 0) {
		if e.Kind == api.File {
			have[e.Path] = e.CID
		}
	}
	// Each pass over the commit walks up from every file, and the chain of
	// folders needs one pass for each of them.
	ops := []api.Op{{Kind: api.OpDelete, Path: deep + "/old", Base: at(deep + "/old").Rev}, {Kind: api.OpMove, Path: "p/g/b", To: "p/g/e", Base: at("p/g/b").Rev}}
	for i := range 160 {
		ops = append(ops, fzPut(fmt.Sprintf("%s/f%d", deep, i), "x", 0))
	}
	last := commit(append(ops, chain(t, all, 20, "c", "d")...)...)

	start := time.Now()
	changes := feedAfter(t, in, after)
	if got, want := brief(changes), []string{"restore p/g"}; !slices.Equal(got, want) {
		t.Fatalf("told %d changes, such as %.200q, want %q", len(got), got, want)
	}
	if took := time.Since(start); took > time.Minute {
		t.Errorf("took %v", took)
	}
	if c := changes[0]; c.Message != "" || c.Entry.Path != "p/g" || c.Entry.Deleted {
		t.Errorf("told %s", asJSON(t, c))
	}
	told, err := in.CommitAt(bg, last)
	must(t, err)
	if told.Message != "" || len(told.Reads) != 0 {
		t.Errorf("CommitAt tells %s", asJSON(t, told))
	}
	page, err := all.Changes(bg, after, api.MaxPage)
	must(t, err)
	if n := len(page.Changes); n < 160 {
		t.Errorf("the owner is told %d changes", n)
	}
	info, err = in.Info(bg)
	must(t, err)
	if _, err := gitio.Export(bg, in, gitio.NewWriter(io.Discard), gitio.Options{Ref: "refs/heads/main", After: after, Have: have, UpTo: info.Seq}); err != nil {
		t.Errorf("export: %v", err)
	}

	ctx := &ending{Context: bg, after: 20}
	if _, err := in.Changes(ctx, after, 0); !errors.Is(err, context.Canceled) {
		t.Errorf("after the request ended: %v", err)
	}
	if ctx.asked > ctx.after+3 {
		t.Errorf("went on for %d more looks", ctx.asked-ctx.after)
	}

}

// Past its steps a story also says that a folder above the caller's moved.
func TestStoryPastItsSteps(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	commitPaths(t, all, fzPut("p/g/a", "1", 0))
	seq := commitPaths(t, all, fzPut("p/g/b", "2", 0), api.Op{Kind: api.OpMove, Path: "p", To: "r"})
	for budget, want := range map[int][]string{maxSteps: {"put p/g/b (1)", "move r/g from p/g"}, 30: {"restore r/g", "move r/g from p/g"}} {
		var told []api.Change
		must(t, in.view(bg, func(a access) error {
			a.scope.budget = budget
			return a.tree.q.each(`SELECT `+logColumns+` FROM changes c`+nodeJoin+`WHERE c.drive = ? AND c.seq = ? ORDER BY c.n`, []any{a.tree.drive, seq},
				func(rows *sql.Rows) (bool, error) {
					r, err := scanLogged(rows, false)
					if err != nil {
						return false, err
					}
					c, ok, err := a.shown(r)
					if ok {
						told = append(told, c)
					}
					return true, err
				})
		}))
		if got := brief(told); !slices.Equal(got, want) {
			t.Errorf("with %d steps told %q, want %q", budget, got, want)
		}
	}
}

// A commit can need more passes than a story takes. Then it is not told from
// what the last one found, which can be names from the middle of the commit.
func TestStoryThatDoesNotSettle(t *testing.T) {
	t.Parallel()
	middle := regexp.MustCompile(`p/g/c[0-9]|/gone`)
	for _, n := range []int{20, 21, 200} {
		all, in := folderReader(t)
		seq := commitPaths(t, all, fzPut("q/c0/seed", "3", 0))
		commitPaths(t, all, chain(t, all, n, "c", "d")...)
		changes := feedAfter(t, in, seq)
		got := brief(changes)
		var want []string
		if n > 20 {
			want = []string{"restore p/g"}
		} else {
			for i := range n {
				want = append(want, fmt.Sprintf("restore p/g/d%d", i))
			}
			slices.Sort(got)
			slices.Sort(want)
		}
		if !slices.Equal(got, want) || middle.MatchString(asJSON(t, changes)) {
			t.Errorf("%d folders: told %d changes, such as %.200q, want %.200q", n, len(got), got, want)
		}
	}
}

// chain moves a folder in, makes the next one inside it and moves that out
// beside it, n folders in all, and renames them all at the end. It returns the
// ops, for which the folder q/c0 has to be there.
func chain(t *testing.T, d *Drive, n int, first, then string) []api.Op {
	t.Helper()
	q, err := d.Stat(bg, "q/c0")
	must(t, err)
	at := func(name string, i int) string { return fmt.Sprintf("p/g/%s%d", name, i) }
	ops := []api.Op{{Kind: api.OpMove, Path: "q/c0", To: at(first, 0), Base: q.Rev}}
	for i := 1; i < n; i++ {
		in := fmt.Sprintf("%s/%s%d", at(first, i-1), first, i)
		ops = append(ops, api.Op{Kind: api.OpMkdir, Path: in}, api.Op{Kind: api.OpMove, Path: in, To: at(first, i)})
	}
	gone := at(first, n-1) + "/gone"
	ops = append(ops, fzPut(gone, "made and deleted", 0), api.Op{Kind: api.OpDelete, Path: gone})
	for i := range n {
		ops = append(ops, api.Op{Kind: api.OpMove, Path: at(first, i), To: at(then, i)})
	}
	ops[len(ops)-n].Base = q.Rev
	return ops
}
