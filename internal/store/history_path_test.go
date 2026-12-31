package store

import (
	"database/sql"
	"fmt"
	"maps"
	"math/rand/v2"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// Looking for the entries of a path, or of the caller's folder, first gives the same
// history as reading the whole log, in a drive and in a draft, also to those who see
// only a folder.
func TestHistoryOfAPathIsTheSameByEntry(t *testing.T) {
	t.Parallel()
	asked, told := 0, 0
	fzSeeds(t, 4, func(seed uint64) bool {
		rng := rand.New(rand.NewPCG(seed, 7))
		draftAt := 0
		if seed%2 == 0 {
			draftAt = 1 + rng.IntN(60)
		}
		r := fzNewRun(t, t.TempDir(), draftAt == 0, draftAt)
		defer r.close()
		g := &fzGen{rng: rng, moveG: draftAt == 0}
		for uid := range 90 {
			if err := r.do(g.step(r, uid)); err != nil {
				t.Errorf("seed %d, step %d: %v", seed, uid, err)
				return false
			}
		}
		readers := []*Drive{r.d[fzFull].(*Drive), r.d[fzScoped].(*Drive), r.d[fzReader].(*Drive)}
		if draftAt == 0 {
			m, all := &mess{rng: rng}, readers[fzFull]
			for range 20 { // commits that move several folders; some are refused
				m.read(treeAt(t, all, 0))
				if m.has(r.grantID[1]) {
					ops, _ := m.ops(r.grantID[1], 0)
					all.Commit(bg, api.CommitRequest{Key: api.NewKey(), Deletes: api.GuardMeant, Ops: ops})
				}
			}
			// More than a page reads before it looks for the entries of a folder.
			aside := make([]api.Op, readFirst)
			for i := range aside {
				aside[i] = put(fmt.Sprintf("aside/%d", i), text("x"))
			}
			_, err := all.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: aside})
			must(t, err)
			readers = append(readers, folderDraft(t, rng, readers[fzFull], readers[fzScoped]))
		}
		paths := map[string]bool{"nothing/here": true}
		if err := r.s.read(bg, func(q *conn) error {
			return q.each(`SELECT path FROM changes WHERE path NOT LIKE 'aside/%' UNION SELECT was FROM changes`, nil, func(rows *sql.Rows) (bool, error) {
				var p string
				err := rows.Scan(&p)
				for ; p != "" && p != "."; p = path.Dir(p) {
					paths[p] = true
				}
				return true, err
			})
		}); err != nil {
			t.Fatal(err)
		}
		asks := slices.AppendSeq(slices.Repeat([]string{""}, 10), maps.Keys(paths))
		for who, d := range readers {
			all := func(opt api.HistoryOptions, byEntry bool) string {
				out := ""
				for {
					page, err := d.history(bg, opt, byEntry)
					if err != nil {
						return out + err.Error()
					}
					for _, c := range page.Changes {
						out += asJSON(t, c) + "\n"
						told++
					}
					if !page.More {
						return out
					}
					if opt.Before = page.Next; who == fzFull {
						out += fmt.Sprintln("page", page.Next)
					}
				}
			}
			for _, p := range asks {
				opt := api.HistoryOptions{Path: p, Limit: rng.IntN(8)}
				if rng.IntN(3) == 0 {
					opt.Before = rng.Int64N(120)
				}
				asked++
				if got, want := all(opt, true), all(opt, false); got != want {
					t.Errorf("seed %d, draft at %d, caller %d, %+v:\n%s\nwant\n%s", seed, draftAt, who, opt, got, want)
					return false
				}
			}
		}
		return true
	})
	if t.Logf("%d questions, %d changes told", asked, told); told == 0 {
		t.Error("nothing was told")
	}
}

// A folder above the caller's that was once inside it leads to the folders above
// that one, which moved the caller's folder too.
func TestHistoryOfAPathBelowAFolderThatWasInside(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	commitPaths(t, all, api.Op{Kind: api.OpMkdir, Path: "p/g/m"}, api.Op{Kind: api.OpMkdir, Path: "secret"})
	for _, m := range [][2]string{{"p/g/m", "m"}, {"p/g", "m/g"}, {"m", "z/m"}, {"z", "y"}} {
		commitPaths(t, all, api.Op{Kind: api.OpMove, Path: m[0], To: m[1]})
	}
	commitPaths(t, all, api.Op{Kind: api.OpMove, Path: "secret", To: "y/secret"})
	page, err := in.History(bg, api.HistoryOptions{Path: "y/m/g"})
	must(t, err)
	if got, want := brief(page.Changes), []string{"move y/m/g from z/m/g"}; !slices.Equal(got, want) {
		t.Errorf("told %q, want %q", got, want)
	}
}

// Someone limited to a quiet folder gets its history in one page, however much
// happened elsewhere since. A page of the log ends after maxScan changes.
func TestHistoryOfAQuietFolderIsOnePage(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	commitPaths(t, all, fzPut("p/g/a", "1", 0))
	for i := range maxScan/api.MaxOps + 1 {
		ops := make([]api.Op, api.MaxOps)
		for j := range ops {
			ops[j] = put(fmt.Sprintf("busy/%d/%d", i, j), text("x"))
		}
		_, err := all.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
		must(t, err)
	}
	page, err := in.History(bg, api.HistoryOptions{Limit: 20})
	must(t, err)
	if got, want := brief(page.Changes), []string{"put p/g/a (1)", "mkdir p/g"}; !slices.Equal(got, want) || page.More {
		t.Errorf("told %q, more %v, want %q", got, page.More, want)
	}
}

// All that someone limited to a folder learns of a commit that is too much to tell
// is to list it again. That stays so for a commit elsewhere, long ago.
func TestHistoryOfAQuietFolderTellsOfACommitThatIsTooMuch(t *testing.T) {
	t.Parallel()
	all, in := folderReader(t)
	commit := func(n int, op func(i int) api.Op) []api.OpResult {
		t.Helper()
		ops := make([]api.Op, n)
		for i := range ops {
			ops[i] = op(i)
		}
		res, err := all.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
		must(t, err)
		return res.Results
	}
	deep := "q" + strings.Repeat("/a", 1900)
	commit(1, func(int) api.Op { return api.Op{Kind: api.OpMkdir, Path: deep} })
	made := commit(api.MaxOps, func(i int) api.Op { return api.Op{Kind: api.OpMkdir, Path: fmt.Sprintf("%s/%d", deep, i)} })
	commit(api.MaxOps, func(i int) api.Op {
		return api.Op{Kind: api.OpMove, ID: made[i].Entry.ID, Base: made[i].Entry.Rev, To: fmt.Sprintf("%s/to %d", deep, i)}
	})
	commit(readFirst, func(i int) api.Op { return put(fmt.Sprintf("aside/%d", i), text("x")) })
	page, err := in.History(bg, api.HistoryOptions{Limit: 20})
	must(t, err)
	if got, want := brief(page.Changes), []string{"restore p/g", "mkdir p/g"}; !slices.Equal(got, want) || page.More {
		t.Errorf("told %q, more %v, want %q", got, page.More, want)
	}
}

// folderDraft is a draft of the folder that in sees, with changes of its own.
func folderDraft(t *testing.T, rng *rand.Rand, all, in *Drive) *Drive {
	t.Helper()
	info, err := in.Info(bg)
	if api.CodeOf(err) == api.CodeNotFound { // it is in the trash
		return all
	}
	must(t, err)
	made, err := all.by.CreateDraft(bg, all.id, api.DraftRequest{Name: "try", Folder: info.Prefix})
	must(t, err)
	d, err := all.by.Open(bg, made.ID)
	must(t, err)
	top, err := d.Stat(bg, info.Prefix)
	must(t, err)
	m := &mess{rng: rng, n: 1000}
	for range 10 {
		m.read(slices.DeleteFunc(treeAt(t, d, 0), func(e api.Entry) bool { return e.ID == top.ID }))
		if len(m.nodes) == 0 {
			_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put(info.Prefix+"/"+m.name(), text("x"))}})
			must(t, err)
			continue
		}
		now, err := d.Info(bg)
		must(t, err)
		n := m.nodes[rng.IntN(len(m.nodes))]
		op := api.Op{Kind: api.OpMove, ID: n.id, Base: n.rev, To: info.Prefix + "/" + m.name()}
		if rng.IntN(3) == 0 {
			if op = (api.Op{Kind: api.OpDelete, ID: n.id, Base: n.rev}); n.folder {
				op.Base = now.Seq
			}
		}
		_, err = d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Deletes: api.GuardMeant, Ops: []api.Op{op, put(info.Prefix+"/"+m.name()+"/"+m.name(), text("x"))}})
		if err != nil {
			t.Fatalf("%v: %+v in %+v", err, op, n)
		}
	}
	return d.(*Drive)
}

func (m *mess) has(id string) bool {
	return slices.ContainsFunc(m.nodes, func(n *messNode) bool { return n.id == id })
}

// The entries of a path are found and read by index: a whole read of the log
// takes many times as long already in a small drive.
func TestHistoryOfAPathNeedsNotTheWholeLog(t *testing.T) {
	if testing.Short() {
		t.Skip("makes 20,000 files")
	}
	s, _, whole := owned(t, t.TempDir(), nil)
	defer s.Close()
	d := whole.(*Drive)
	for k := 0; k < 20000; k += 50 {
		req := api.CommitRequest{Key: api.NewKey()}
		for i := k; i < k+50; i++ {
			req.Ops = append(req.Ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("part %d/note %d.md", i%200, i), Content: &api.Content{Size: 1, Inline: []byte("x")}})
		}
		if _, err := d.Commit(bg, req); err != nil {
			t.Fatal(err)
		}
	}
	for p, limit := range map[string]time.Duration{"part 7/note 407.md": 5, "no/such": 5, "part 7": 1} {
		best := [2]time.Duration{time.Hour, time.Hour}
		for range 20 {
			for i, byEntry := range []bool{false, true} {
				start := time.Now()
				if _, err := d.history(bg, api.HistoryOptions{Path: p}, byEntry); err != nil {
					t.Fatal(err)
				}
				best[i] = min(best[i], time.Since(start))
			}
		}
		t.Logf("%s: %v, by entry %v", p, best[0], best[1])
		if best[1] > best[0]/limit {
			t.Errorf("%s takes %v by entry and %v from the whole log", p, best[1], best[0])
		}
	}
}
