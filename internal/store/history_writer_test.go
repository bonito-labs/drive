package store

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"modernc.org/sqlite"

	"github.com/bonito-labs/drive/internal/api"
)

// The history of a person or session is what the whole history has of them, in
// the same order and in whole commits, with any other filter and for any reader.
func TestHistoryOfAWriterIsAPartOfTheWhole(t *testing.T) {
	t.Parallel()
	asked, told := 0, 0
	fzSeeds(t, 4, func(seed uint64) bool {
		rng := rand.New(rand.NewPCG(seed, 11))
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
			readers = append(readers, folderDraft(t, rng, readers[fzFull], readers[fzScoped]))
		}
		for who, d := range readers {
			read := func(ask func(context.Context, api.HistoryOptions) (api.ChangePage, error), opt api.HistoryOptions) (pages [][]api.Change) {
				for {
					page, err := ask(bg, opt)
					if api.CodeOf(err) == api.CodeNotFound { // the folder is in the trash
						return [][]api.Change{nil}
					}
					must(t, err)
					pages = append(pages, page.Changes)
					if !page.More {
						return pages
					}
					opt.Before = page.Next
				}
			}
			// The entry of a change can be told as it was before, with who wrote that.
			writer := func(seq int64) (user, session string) {
				must(t, r.s.read(bg, func(q *conn) error {
					drive, err := q.driveAt(d.n, seq)
					if err != nil {
						return err
					}
					_, err = q.get(`SELECT user, session FROM commits WHERE drive = ? AND seq = ?`, []any{drive, seq}, &user, &session)
					return err
				}))
				return user, session
			}
			for range 60 {
				opt := api.HistoryOptions{
					User:    fzPick(rng, []string{"", "usr_ada", "usr_bob", "usr_nobody"}),
					Session: fzPick(rng, []string{"", "s1", "s2", "s3"}),
					Path:    fzPick(rng, []string{"", "", fzTop, fzGrant}),
					Limit:   rng.IntN(8),
				}
				if rng.IntN(3) == 0 {
					opt.Before = rng.Int64N(120)
				}
				if rng.IntN(3) == 0 {
					until := r.clock.now().Add(-time.Duration(rng.IntN(100)) * time.Minute)
					opt.Until = &until
				}
				whole := opt
				whole.User, whole.Session, whole.Limit = "", "", 0
				log := func(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
					return d.history(ctx, opt, false)
				}
				want := slices.DeleteFunc(slices.Concat(read(log, whole)...), func(c api.Change) bool {
					user, session := writer(c.Seq)
					return opt.User != "" && user != opt.User || opt.Session != "" && session != opt.Session
				})
				pages := read(d.History, opt)
				asked++
				told += len(want)
				if got := slices.Concat(pages...); asJSON(t, append([]api.Change{}, got...)) != asJSON(t, append([]api.Change{}, want...)) {
					t.Errorf("seed %d, draft at %d, caller %d, %+v:\n%s\nwant\n%s", seed, draftAt, who, opt, asJSON(t, got), asJSON(t, want))
					return false
				}
				for i, page := range pages[:len(pages)-1] {
					if who != fzFull {
						break // what a reader does not see can end a page early
					}
					// A page ends with the commit that fills it.
					n := len(page)
					if n < pageLimit(opt.Limit) || page[max(0, pageLimit(opt.Limit)-1)].Seq != page[n-1].Seq || len(pages[i+1]) > 0 && pages[i+1][0].Seq >= page[n-1].Seq {
						t.Errorf("seed %d, caller %d, %+v: page %d has %s", seed, who, opt, i, asJSON(t, page))
						return false
					}
				}
			}
		}
		return true
	})
	if t.Logf("%d questions, %d changes told", asked, told); told == 0 {
		t.Error("nothing was told")
	}
}

// A page of someone's history costs the same however much they did before.
func TestHistoryOfAWriterReadsOnePage(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	a, d := person(t, s)
	me, err := a.Me(bg)
	must(t, err)
	save := func(from, to int) {
		t.Helper()
		for i := from; i < to; i++ {
			_, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Session: "s1", Ops: []api.Op{put(fmt.Sprintf("%d.txt", i), text("x"))}})
			must(t, err)
		}
	}
	// looked is how many database pages the readers have looked at.
	looked := func() (n int) {
		t.Helper()
		for range readerCount {
			<-s.readers
			q := s.takeReader(true) // visit each reader once, oldest first
			err := q.c.Raw(func(c any) error {
				for _, op := range []sqlite.DBStatusOp{sqlite.DBStatusCacheHit, sqlite.DBStatusCacheMiss} {
					now, _, err := c.(sqlite.DBStatus).Status(op, false)
					if err != nil {
						return err
					}
					n += now
				}
				return nil
			})
			s.putReader(q)
			must(t, err)
		}
		return n
	}
	asks := map[string]api.HistoryOptions{
		"user":             {User: me.User.ID},
		"session":          {Session: "s1"},
		"user and session": {User: me.User.ID, Session: "s1"},
		"older page":       {User: me.User.ID, Before: 50},
	}
	cost := func() map[string]int {
		t.Helper()
		all := map[string]int{}
		for name, opt := range asks {
			opt.Limit = 5
			before := looked()
			page, err := d.History(bg, opt)
			must(t, err)
			if len(page.Changes) != 5 || !page.More {
				t.Fatalf("%s: %+v", name, page)
			}
			all[name] = looked() - before
		}
		return all
	}
	save(0, 100)
	few := cost()
	save(100, 1000)
	many := cost()
	t.Logf("pages looked at after 100 commits %v, after 1,000 %v", few, many)
	for name := range asks {
		if many[name] > 2*few[name] {
			t.Errorf("%s: a page looks at %d database pages after 100 commits and %d after 1,000", name, few[name], many[name])
		}
	}
}
