package store

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func put(p string, c *api.Content) api.Op { return api.Op{Kind: api.OpPut, Path: p, Content: c} }

func commitOps(d api.Drive, ops ...api.Op) error {
	_, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
	return err
}

func held(t *testing.T, s *Store) (bytes int64) {
	t.Helper()
	if err := s.read(bg, func(q *conn) error {
		_, err := q.get(`SELECT COALESCE(SUM(LENGTH(request)), 0) FROM held`, nil, &bytes)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return bytes
}

func TestWhatWaitsCountsAgainstTheQuota(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, _ := d.Info(bg)
	gone := many(t, d, "team", 100)
	_, bot := agent(t, a, d, "team", 0)
	putAside(t, bot, gone[:60]...)
	if err := s.SetQuota(bg, info.ID, 100_000); err != nil {
		t.Fatal(err)
	}
	big := &api.Content{Size: 60_000, Inline: noise(60_000)}
	full := 0
	for i := range 30 {
		switch err := commitOps(bot, put("team/big", big), gone[60+i]); api.CodeOf(err) {
		case api.CodeHeld:
		case api.CodeFull:
			full++
		default:
			t.Fatal(err)
		}
		big.Inline = noise(60_000)
	}
	if got := held(t, s); full != 29 || got > 100_000 {
		t.Fatalf("%d refused, %d bytes wait", full, got)
	}
	// Others do not get the room that the waiting commit takes.
	if err := commitOps(d, put("mine", &api.Content{Size: 60_000, Inline: noise(60_000)})); api.CodeOf(err) != api.CodeFull {
		t.Fatal(err)
	}
	// A delete brings nothing, so a full drive still holds it.
	if err := commitOps(bot, gone[99]); api.CodeOf(err) != api.CodeHeld {
		t.Fatal(err)
	}
	holds, err := d.Holds(bg)
	if err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}
	if got, err := apitest.Settle(bg, d, holds[0].ID, true); err != nil || got.Stale != 0 {
		t.Fatal(got, err)
	}
	sound(t, s)
}

func TestWhatWaitsCountsAsAdded(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	gone := many(t, d, "team", 30)
	_, bot := agent(t, a, d, "team", 0)
	if err := s.SetUploadLimit(bg, 100_000); err != nil {
		t.Fatal(err)
	}
	first := &api.Content{Size: 60_000, Inline: noise(60_000)}
	_, hold := putAside(t, bot, append(gone[:25:25], put("team/a", first))...)
	err := commitOps(bot, put("team/b", &api.Content{Size: 60_000, Inline: noise(60_000)}), gone[25])
	if api.CodeOf(err) != api.CodeFull || !strings.Contains(err.Error(), "24 hours") {
		t.Fatal(err)
	}
	settle(t, d, hold, api.HoldResult{Applied: 1, Files: 25})
	// Approving did not count it again.
	if err := commitOps(bot, put("team/c", &api.Content{Size: 30_000, Inline: noise(30_000)})); err != nil {
		t.Fatal(err)
	}
}

func TestTheQuotaTellsNothingOfOtherFolders(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, _ := d.Info(bg)
	secret, large := []byte("pin=4931"), noise(100<<10)
	save(t, d, "private/pin", 0, text(string(secret)))
	save(t, d, "private/large", 0, send(t, d, large))
	save(t, d, "team/own", 0, text("own file"))
	_, bot := agent(t, a, d, "team", 0)
	// Sent while there was room, so the access may name them.
	guess, wrong := send(t, bot, large), send(t, bot, noise(100<<10))
	used := used(t, s)
	if err := s.SetQuota(bg, info.ID, used+4); err != nil {
		t.Fatal(err)
	}
	refused := func(c *api.Content) string {
		t.Helper()
		err := commitOps(bot, put("team/guess", c))
		if api.CodeOf(err) != api.CodeFull {
			t.Fatal("told apart:", err)
		}
		return err.Error()
	}
	for _, pair := range [][2]*api.Content{{text(string(secret)), text("pin=0000")}, {guess, wrong}} {
		if one, other := refused(pair[0]), refused(pair[1]); one != other || strings.Contains(one, "B") {
			t.Fatal(one, "/", other)
		}
	}
	if err := commitOps(bot, put("team/again", text("own file"))); err != nil {
		t.Fatal("what it sees costs nothing:", err)
	}
	block := noise(70 << 10)
	if err := bot.PutBlock(bg, api.HashBlock(block), block); api.CodeOf(err) != api.CodeFull || strings.Contains(err.Error(), "kB") {
		t.Fatal(err)
	}
	if err := commitOps(d, put("mine", text("pin=4931"))); err != nil {
		t.Fatal("a person sees it all:", err)
	}
}

func TestTheUploadLimitTellsNothingOfOtherFolders(t *testing.T) {
	for _, known := range []bool{true, false} {
		s, a, d := owned(t, t.TempDir(), nil)
		large := noise(100 << 10)
		small := noise(10 << 10)
		many(t, d, "team", 1)
		if known {
			save(t, d, "private/large", 0, send(t, d, large))
			save(t, d, "private/small", 0, &api.Content{Size: int64(len(small)), Inline: small})
		}
		_, bot := agent(t, a, d, "team", 0)
		if err := s.SetUploadLimit(bg, 120<<10); err != nil {
			t.Fatal(err)
		}
		// Sending again what this access sent counts once.
		for range 3 {
			if err := bot.PutBlock(bg, api.HashBlock(large), large); err != nil {
				t.Fatal(known, err)
			}
		}
		if err := commitOps(bot, put("team/small", &api.Content{Size: int64(len(small)), Inline: small})); err != nil {
			t.Fatal(known, err)
		}
		more := noise(11 << 10)
		if err := bot.PutBlock(bg, api.HashBlock(more), more); api.CodeOf(err) != api.CodeFull {
			t.Fatal("told apart:", known, err)
		}
		s.Close()
	}
}

// What an earlier version set aside can name a revision that was still to come.
func TestWaitingDeleteFromTheFuture(t *testing.T) {
	partial := api.HoldResult{Applied: 1, Files: 30, Kept: 1}
	for _, tc := range []struct {
		name          string
		legacy        bool
		before, after time.Duration
		want          api.HoldResult
	}{
		{"legacy same tick", true, time.Second, 0, partial},
		{"legacy later", true, time.Second, time.Nanosecond, partial},
		{"legacy all tied", true, 0, 0, api.HoldResult{Stale: 1, Kept: 31}},
		{"recorded sequence all tied", false, 0, 0, partial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &clock{at: time.Unix(1_700_000_000, 0)}
			s, a, d := owned(t, t.TempDir(), c.now)
			defer s.Close()
			many(t, d, "team", 30)
			_, bot := agent(t, a, d, "", 0)
			info, err := d.Info(bg)
			must(t, err)
			c.add(tc.before)
			_, id := putAside(t, bot, api.Op{Kind: api.OpDelete, Path: "team", Base: info.Seq})
			if tc.legacy {
				must(t, s.write(bg, func(tx *txn) error {
					return tx.exec(`UPDATE held SET request = CAST(json_remove(json_set(CAST(request AS TEXT), '$.ops[0].base', 4611686018427387904), '$.seen') AS BLOB) WHERE hold = ?`, id)
				}))
			}
			c.add(tc.after)
			save(t, d, "team/new", 0, text("n"))

			shown, err := d.Held(bg, id)
			must(t, err)
			if shown.Would == nil || *shown.Would != tc.want || slices.Contains(shown.Goes, "team/new") {
				t.Fatalf("preview %+v, files %v, want %+v", shown.Would, shown.Goes, tc.want)
			}
			got, err := d.SettleHold(bg, id, true, shown.Mark)
			must(t, err)
			if got != *shown.Would {
				t.Fatalf("applied %+v, previewed %+v", got, *shown.Would)
			}
			reads(t, d, entry(t, d, "team/new").ID, 0, []byte("n"))
		})
	}
}
