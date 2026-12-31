package store

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

// writersDrive answers for writers from pages of a few commits, or as a server
// that does not know of them when most is 0.
type writersDrive struct {
	*Drive
	most    int
	learned map[api.Actor]bool
}

func (d writersDrive) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	if d.most > 0 && opt.ForWriters {
		if page, ok, err := d.writers(ctx, opt, d.most); ok || err != nil {
			for _, w := range page.Writers {
				d.learned[w] = true
			}
			return page, err
		}
	}
	opt.ForWriters, opt.Since = false, nil
	return d.Drive.History(ctx, opt)
}

// A name means the same person, or is refused in the same words, whether the
// store lists who wrote or the whole history is read for it.
func TestWritersNameTheSamePerson(t *testing.T) {
	t.Parallel()
	users := []string{"", "u1", "u2", "u3"}
	people := []string{"Ada", "ada", "Sam", "Sam", "", "u1", "Zoë"}
	labels := []string{"", "", "Claude Code on studio", "claude-code on laptop", "Claude", "Codex", "laptop", "LAPTOP", "Sam (laptop)"}
	texts := slices.Concat(users[1:], people[:4], labels[2:], []string{"claude", "Claude-Code", "claude code on", "cod", "lap", "zoë", "SAM", "sam (LAPTOP)", "Ada (Codex)", "nobody"})
	ends := map[string]int{}
	fzSeeds(t, 4, func(seed uint64) bool {
		rng := rand.New(rand.NewPCG(seed, 12))
		draftAt := 0
		if seed%2 == 0 {
			draftAt = 1 + rng.IntN(60)
		}
		r := fzNewRun(t, t.TempDir(), draftAt == 0, draftAt)
		defer r.close()
		g := &fzGen{rng: rng, moveG: draftAt == 0}
		for uid := range 60 {
			if err := r.do(g.step(r, uid)); err != nil {
				t.Errorf("seed %d, step %d: %v", seed, uid, err)
				return false
			}
		}
		readers := []*Drive{r.d[fzFull].(*Drive), r.d[fzScoped].(*Drive), r.d[fzReader].(*Drive)}
		if draftAt == 0 {
			readers = append(readers, folderDraft(t, rng, readers[fzFull], readers[fzScoped]))
		}
		// Names change, are used again and stay behind when someone is removed,
		// and clocks go back.
		start := r.clock.now()
		few := 1 + rng.IntN(len(labels))
		must(t, r.s.write(bg, func(x *txn) error {
			type key struct{ drive, seq int64 }
			var all []key
			for _, d := range readers {
				spans, err := x.spans(d.n, 0, math.MaxInt64)
				if err != nil {
					return err
				}
				for _, span := range spans {
					for seq := span.after + 1; seq <= min(span.upTo, 300); seq++ {
						all = append(all, key{span.drive, seq})
					}
				}
			}
			for _, k := range all {
				if err := x.exec(`UPDATE commits SET user = ?, name = ?, label = ?, time = ? WHERE drive = ? AND seq = ?`,
					fzPick(rng, users), fzPick(rng, people), labels[rng.IntN(few)], start.Add(time.Duration(rng.IntN(20))*time.Minute).UnixNano(), k.drive, k.seq); err != nil {
					return err
				}
			}
			return nil
		}))
		for who, d := range readers {
			read := func(opt api.HistoryOptions) (all []api.Change) {
				for {
					page, err := d.History(bg, opt)
					if api.CodeOf(err) == api.CodeNotFound { // the folder is in the trash
						return nil
					}
					must(t, err)
					if all = append(all, page.Changes...); !page.More {
						return all
					}
					opt.Before = page.Next
				}
			}
			seen := map[api.Actor]bool{}
			for _, c := range read(api.HistoryOptions{}) {
				seen[api.Actor{User: c.Entry.Actor.User, Name: c.Entry.Actor.Name, Label: c.Entry.Actor.Label}] = true
			}
			learned := map[api.Actor]bool{}
			for range 150 {
				text := fzPick(rng, texts)
				var since *time.Time
				if rng.IntN(3) > 0 {
					at := start.Add(time.Duration(rng.IntN(22))*time.Minute + time.Duration(rng.IntN(3)-1))
					if rng.IntN(10) == 0 {
						at = fzPick(rng, []time.Time{{}, time.Unix(0, math.MinInt64), time.Unix(0, math.MaxInt64), time.Date(12000, 1, 1, 0, 0, 0, 0, time.UTC)})
					}
					since = &at
				}
				most := fzPick(rng, []int{1, 2, 7, 50, maxWriterScan})
				user, label, err := history.Person(bg, writersDrive{Drive: d, most: most, learned: learned}, text, since)
				wantUser, wantLabel, wantErr := history.Person(bg, writersDrive{Drive: d}, text, since)
				if user != wantUser || label != wantLabel || !reflect.DeepEqual(err, wantErr) {
					t.Errorf("seed %d, draft at %d, caller %d, %q since %v, pages of %d: %q, %q, %v, want %q, %q, %v", seed, draftAt, who, text, since, most, user, label, err, wantUser, wantLabel, wantErr)
					return false
				}
				switch ends["asked"]++; {
				case err == nil:
					ends["found"]++
				case strings.Contains(err.Error(), "Say which"):
					ends["ambiguous"]++
				case strings.Contains(err.Error(), "Nobody"):
					ends["nobody"]++
				}
			}
			for w := range learned {
				if !seen[w] {
					t.Errorf("seed %d, caller %d learned of %+v, who is in no change they see", seed, who, w)
				}
			}
			info, err := d.Info(bg)
			if api.CodeOf(err) == api.CodeNotFound {
				continue
			}
			must(t, err)
			if limited := info.Prefix != ""; limited != (len(learned) == 0) {
				t.Errorf("seed %d, caller %d, limited to %q, was told %d writers", seed, who, info.Prefix, len(learned))
			}
			// What the caller gets when the hint does not apply is the plain history.
			since := start.Add(10 * time.Minute)
			opts := []api.HistoryOptions{{User: "u1"}, {Session: "s1"}, {Path: fzTop}, {Until: &since}, {ID: "none"}}
			if info.Prefix != "" {
				opts = append(opts, api.HistoryOptions{})
			}
			for _, opt := range opts {
				plain := asJSON(t, read(opt))
				opt.ForWriters, opt.Since = true, &since
				if asJSON(t, read(opt)) != plain {
					t.Errorf("seed %d, caller %d: %+v is not the plain history", seed, who, opt)
				}
			}
		}
		return true
	})
	if t.Logf("%v", ends); ends["found"] == 0 || ends["ambiguous"] == 0 || ends["nobody"] == 0 {
		t.Errorf("too few kinds of answers: %v", ends)
	}
}

func TestWritersComeInPages(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	_, whole := person(t, s)
	d := whole.(*Drive)
	const commits = maxWriters + 10
	must(t, s.write(bg, func(x *txn) error {
		if err := x.exec(`WITH RECURSIVE i(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM i WHERE n < ?)
			INSERT INTO commits (drive, seq, time, user, name, label, kind, session, message) SELECT ?, n, n, 'u1', 'Ada', 'agent ' || n, 'agent', '', '' FROM i`, commits, d.n); err != nil {
			return err
		}
		return x.exec(`UPDATE drives SET seq = ? WHERE n = ?`, commits, d.n)
	}))
	for _, tc := range []struct {
		most  int
		pages []int
	}{{maxWriterScan, []int{maxWriters, 10}}, {6000, []int{6000, 4010}}, {commits, []int{maxWriters, 10}}} {
		var pages []int
		n := commits
		for opt := (api.HistoryOptions{ForWriters: true}); ; {
			page, ok, err := d.writers(bg, opt, tc.most)
			if must(t, err); !ok {
				t.Fatal("no writers")
			}
			for _, w := range page.Writers {
				if want := (api.Actor{User: "u1", Name: "Ada", Label: fmt.Sprintf("agent %d", n)}); w != want {
					t.Fatalf("%+v, want %+v", w, want)
				}
				n--
			}
			if pages = append(pages, len(page.Writers)); !page.More {
				break
			}
			opt.Before = page.Next
		}
		if !slices.Equal(pages, tc.pages) {
			t.Errorf("%d commits a page: %v, want %v", tc.most, pages, tc.pages)
		}
	}
}
