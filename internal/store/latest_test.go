package store

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestLatest(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	open := suite(s)
	boss := open(t, apitest.Grant{Actor: api.Actor{User: "usr_boss", Name: "Boss", Label: "laptop"}})
	ada := open(t, apitest.Grant{Actor: api.Actor{User: "usr_ada", Name: "Ada", Label: "Codex", Kind: api.AgentToken, Session: "s1"}})
	commit := func(d api.Drive, ops ...api.Op) api.CommitResult {
		t.Helper()
		r, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: ops})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	put := func(path, text string) api.Op {
		return api.Op{Kind: api.OpPut, Path: path, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}
	}
	id := func(path string) string {
		t.Helper()
		e, err := boss.Stat(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	check := func(d api.Drive, path string, seq int64, label string) {
		t.Helper()
		folder := id(path)
		got, err := d.(*Drive).Latest(t.Context(), []string{folder, "ent_nothing"})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[folder].Seq != seq || got[folder].Actor.Label != label || got[folder].Time.IsZero() {
			t.Fatalf("%s: got %+v, want %d by %s", path, got, seq, label)
		}
	}

	commit(boss, put("a/b/c/one.txt", "1"), put("d/two.txt", "2"))
	deep := commit(ada, put("a/b/c/three.txt", "3"))
	check(boss, "a", deep.Seq, "Codex")
	check(boss, "a/b/c", deep.Seq, "Codex")
	check(boss, "d", 1, "laptop")

	moved := commit(boss, api.Op{Kind: api.OpMove, ID: deep.Results[0].Entry.ID, Base: deep.Seq, To: "d/three.txt"})
	for _, folder := range []string{"a", "a/b/c", "d"} {
		check(boss, folder, moved.Seq, "laptop")
	}
	one, err := boss.Stat(t.Context(), "a/b/c/one.txt")
	if err != nil {
		t.Fatal(err)
	}
	gone := commit(ada, api.Op{Kind: api.OpDelete, ID: one.ID, Base: one.Rev})
	check(boss, "a", gone.Seq, "Codex")

	narrow := open(t, apitest.Grant{Actor: api.Actor{User: "usr_boss", Name: "Boss", Label: "narrow"}, Prefix: "a/b"})
	if got, err := narrow.(*Drive).Latest(t.Context(), []string{id("a"), id("d"), id("a/b/c")}); err != nil || len(got) != 1 {
		t.Fatalf("a narrow access hears of %+v, %v", got, err)
	}

	if _, err := boss.(*Drive).Latest(t.Context(), make([]string, maxLatest+1)); api.CodeOf(err) != api.CodeInvalid {
		t.Fatalf("too many folders: %v", err)
	}
	if checked, err := s.Verify(t.Context(), false); err != nil || len(checked.Problems) > 0 {
		t.Fatalf("verify: %v %v", checked.Problems, err)
	}
	if err := s.write(bg, func(x *txn) error { return x.exec(`DELETE FROM latest WHERE folder = ?`, id("d")) }); err != nil {
		t.Fatal(err)
	}
	if checked, err := s.Verify(t.Context(), false); err != nil || len(checked.Problems) == 0 {
		t.Fatalf("verify misses a folder that does not know: %v", err)
	}
}

func TestLatestInDraft(t *testing.T) {
	t.Parallel()
	s := fresh(t)
	secret, _ := s.sign(t, api.Actor{User: "usr_boss", Name: "Boss", Label: "laptop"}, api.DeviceToken)
	boss, err := s.Account(secret, "")
	if err != nil {
		t.Fatal(err)
	}
	info, err := boss.CreateDrive(bg, "test")
	if err != nil {
		t.Fatal(err)
	}
	put := func(drive, path string) int64 {
		t.Helper()
		d, err := boss.Open(bg, drive)
		if err != nil {
			t.Fatal(err)
		}
		r, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 1, Inline: []byte("x")}}}})
		if err != nil {
			t.Fatal(err)
		}
		return r.Seq
	}
	latest := func(drive, path string) int64 {
		t.Helper()
		d, err := boss.Open(bg, drive)
		if err != nil {
			t.Fatal(err)
		}
		e, err := d.Stat(bg, path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := d.(*Drive).Latest(bg, []string{e.ID})
		if err != nil {
			t.Fatal(err)
		}
		return got[e.ID].Seq
	}
	first := put(info.ID, "a/one.txt")
	put(info.ID, "b/one.txt")
	draft, err := boss.CreateDraft(bg, info.ID, api.DraftRequest{Name: "try"})
	if err != nil {
		t.Fatal(err)
	}
	if got := latest(draft.ID, "a"); got != first {
		t.Fatalf("in a new draft: %d, want %d", got, first)
	}
	inside := put(draft.ID, "a/two.txt")
	if got := latest(draft.ID, "a"); got != inside {
		t.Fatalf("after a change in the draft: %d, want %d", got, inside)
	}
	if got := latest(info.ID, "a"); got != first {
		t.Fatalf("the drive hears of its draft: %d, want %d", got, first)
	}
	later := put(info.ID, "b/two.txt")
	if got := latest(draft.ID, "b"); got == later {
		t.Fatal("the draft hears of what it does not have yet")
	}
	if _, err := boss.UpdateDraft(bg, draft.ID); err != nil {
		t.Fatal(err)
	}
	if got := latest(draft.ID, "b"); got != later {
		t.Fatalf("after an update: %d, want %d", got, later)
	}
}

// A folder that comes into a caller's own does not tell who worked in it before.
func TestLatestKeepsThePastQuiet(t *testing.T) {
	t.Parallel()
	s, boss, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	save(t, d, "team/a", 0, text("a"))
	_, bot := agent(t, boss, d, "team", 0)
	e := save(t, d, "private/f/fired.txt", 0, text("x"))
	if _, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Session: "layoffs", Ops: []api.Op{{Kind: api.OpDelete, ID: e.ID, Base: e.Rev}}}); err != nil {
		t.Fatal(err)
	}
	f, err := d.Stat(bg, "private/f")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMove, ID: f.ID, Base: f.Rev, To: "team/f"}}}); err != nil {
		t.Fatal(err)
	}
	latest := func() map[string]Touch {
		got, err := bot.(*Drive).Latest(bg, []string{f.ID})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := latest(); len(got) != 0 {
		t.Errorf("told of a change from before: %+v", got)
	}
	now := save(t, d, "team/f/new.txt", 0, text("n"))
	if got := latest()[f.ID]; got.Seq != now.Rev {
		t.Errorf("got %+v, want %d", got, now.Rev)
	}
}
