package store

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

type revision struct {
	Manifest api.Manifest
	Sum      [sha256.Size]byte
}

// told is all that a drive says about its past.
type told struct {
	Log     []api.Change
	Commits map[int64]api.Commit
	Then    map[int64][]api.Entry // what was there after each commit
	Trash   map[int64][]api.Entry
	Of      map[string][]api.Change // the history of each entry
	Files   map[api.Read]revision
	Now     map[string]api.Entry
}

func tell(t testing.TB, d api.Drive) told {
	t.Helper()
	all := told{nil, map[int64]api.Commit{}, map[int64][]api.Entry{}, map[int64][]api.Entry{}, map[string][]api.Change{}, map[api.Read]revision{}, map[string]api.Entry{}}
	for after := int64(0); ; {
		page, err := d.Changes(bg, after, 3)
		if err != nil {
			t.Fatal(err)
		}
		all.Log = append(all.Log, page.Changes...)
		if after = page.Next; !page.More {
			break
		}
	}
	for _, c := range all.Log {
		if _, ok := all.Commits[c.Seq]; !ok {
			commit, err := d.CommitAt(bg, c.Seq)
			if err != nil {
				t.Fatal(err)
			}
			all.Commits[c.Seq], all.Then[c.Seq], all.Trash[c.Seq] = commit, listed(t, d, api.ListOptions{AsOf: c.Seq}), listed(t, d, api.ListOptions{AsOf: c.Seq, Deleted: true})
		}
		id := c.Entry.ID
		if _, ok := all.Of[id]; !ok {
			all.Of[id] = pastOf(t, d, api.HistoryOptions{ID: id, Limit: 2})
			if e, err := d.StatID(bg, id); err == nil {
				all.Now[id] = e
			} else if api.CodeOf(err) != api.CodeNotFound {
				t.Fatal(err)
			}
		}
		if c.Entry.Kind != api.File || c.Entry.Deleted {
			continue
		}
		m, err := d.Manifest(bg, id, c.Seq)
		if err != nil {
			t.Fatal(err)
		}
		data, err := apitest.ReadAll(bg, d, id, c.Seq)
		if err != nil {
			t.Fatal(err)
		}
		all.Files[api.Read{ID: id, Rev: c.Seq}] = revision{m, sha256.Sum256(data)}
	}
	return all
}

func pastOf(t testing.TB, d api.Drive, opt api.HistoryOptions) (all []api.Change) {
	t.Helper()
	for {
		page, err := d.History(bg, opt)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page.Changes...)
		if opt.Before = page.Next; !page.More {
			return all
		}
	}
}

func listed(t testing.TB, d api.Drive, opt api.ListOptions) (all []api.Entry) {
	t.Helper()
	for opt.Recursive = true; ; {
		page, err := d.List(bg, opt)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page.Entries...)
		if opt.Cursor = page.Cursor; opt.Cursor == "" {
			return all
		}
	}
}

// restored takes a backup into a folder and gives the account on a server made from it.
func restored(t testing.TB, s *Store, a *Account, backup string) *Account {
	t.Helper()
	if _, err := s.Backup(bg, backup, false); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "new")
	if lost, err := Restore(bg, backup, to, RestoreOptions{}); err != nil || lost != 0 {
		t.Fatal(lost, err)
	}
	r := open(t, to)
	t.Cleanup(func() { r.Close() })
	if got, err := r.Verify(bg, true); err != nil || len(got.Problems) > 0 {
		t.Fatalf("%+v %v", got, err)
	}
	return &Account{s: r, token: a.token}
}

// sameHistory checks that a drive on a restored server tells the same past.
func sameHistory(t testing.TB, was api.Drive, on *Account) (api.Drive, told) {
	t.Helper()
	info, err := was.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	is, err := on.Open(bg, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	want, got := tell(t, was), tell(t, is)
	if len(want.Log) == 0 || len(want.Files) == 0 {
		t.Fatal("this drive has no history to compare")
	}
	w, g := reflect.ValueOf(want), reflect.ValueOf(got)
	for i := range w.NumField() {
		if !reflect.DeepEqual(w.Field(i).Interface(), g.Field(i).Interface()) {
			t.Errorf("%s differs after a restore\nwas %+v\nis  %+v", w.Type().Field(i).Name, w.Field(i), g.Field(i))
		}
	}
	return is, got
}

func TestRestoreKeepsDrafts(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	accept := func(a *Account, draft api.Draft) int64 {
		t.Helper()
		r, err := a.ReviewDraft(bg, draft.ID)
		if err != nil {
			t.Fatal(err)
		}
		done, err := a.AcceptDraft(bg, draft.ID, api.AcceptRequest{Key: api.NewKey(), Seq: r.Seq, Base: r.Base})
		if err != nil || done.Accepted != 1 {
			t.Fatalf("%+v %v", done, err)
		}
		return done.Seq
	}
	one := save(t, d, "a.txt", 0, text("one\n"))
	taken, on := drafted(t, a, d, "taken")
	save(t, on, "taken.txt", 0, text("taken\n"))
	from := accept(a, taken)
	draft, in := drafted(t, a, d, "try")
	data := noise(100 << 10)
	two := save(t, in, "a.txt", one.Rev, text("two\n"))
	big := save(t, in, "big.bin", 0, send(t, in, data))
	save(t, d, "later.txt", 0, text("later\n"))
	level, on := drafted(t, a, d, "level")
	ready := save(t, on, "ready.txt", 0, text("ready\n"))
	was, err := a.ReviewDraft(bg, draft.ID)
	if err != nil || was.Behind != 1 || len(was.Changed) != 2 {
		t.Fatalf("%+v %v", was, err)
	}

	b := restored(t, s, a, filepath.Join(t.TempDir(), "backup"))
	main, past := sameHistory(t, d, b)
	if c := past.Commits[from]; c.Accepted == nil || c.Accepted.Name != "taken" {
		t.Errorf("the accepted draft is not in its commit: %+v", c)
	}
	sameHistory(t, on, b)
	back, _ := sameHistory(t, in, b)
	reads(t, back, one.ID, one.Rev, []byte("one\n"))
	reads(t, back, two.ID, two.Rev, []byte("two\n"))
	reads(t, back, big.ID, big.Rev, data)
	// A restore preserves the draft, but a review from another server cannot approve it.
	old := api.AcceptRequest{Key: api.NewKey(), Seq: was.Seq, Base: was.Base, Opening: was.Opening}
	if _, err := b.AcceptDraft(bg, draft.ID, old); api.CodeOf(err) != api.CodeStale {
		t.Fatalf("review from before restore: %v", err)
	}
	is, err := b.ReviewDraft(bg, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Only the server epoch changes in this draft's opening.
	suffix := fmt.Sprintf("/%s/%d", draft.ID, draft.Round)
	if was.Opening != s.epoch+suffix || s.epoch == b.s.epoch {
		t.Fatal("expected a new server epoch for the same draft opening")
	}
	was.Opening = b.s.epoch + suffix
	is.Seq = was.Seq
	if !reflect.DeepEqual(is, was) {
		t.Errorf("the draft was %+v\nis %+v", was, is)
	}
	accept(b, level)
	reads(t, main, ready.ID, 0, []byte("ready\n"))
}

func TestRestoreKeepsEveryVersion(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	want := map[api.Read][]byte{}
	var last api.Entry
	put := func(to api.Drive, p string, base int64, data []byte) api.Entry {
		e := save(t, to, p, base, send(t, to, data))
		want[api.Read{ID: e.ID, Rev: e.Rev}] = data
		return e
	}
	next := func(data []byte) api.Entry { last = put(d, "a.bin", last.Rev, data); return last }
	check := func(back api.Drive) {
		for r, data := range want {
			reads(t, back, r.ID, r.Rev, data)
		}
	}
	backup := func(dir string, copied int) {
		got, err := s.Backup(bg, dir, false)
		if err != nil || got.Copied != copied {
			t.Fatalf("copied %d, want %d: %v", got.Copied, copied, err)
		}
	}

	inline, over, big := []byte("inline\n"), noise(api.MaxInline+1), noise(api.BlockSize+100)
	next([]byte{})
	next(inline)
	next(noise(api.MaxInline))
	next(over)
	huge := next(big)
	// Shares the whole first block of big.
	put(d, "twin.bin", 0, append(append([]byte{}, big[:api.BlockSize]...), noise(100<<10)...))
	dir := filepath.Join(t.TempDir(), "backup")
	backup(dir, 3) // over, the shared block, the tail of the twin

	gone := noise(200 << 10)
	next(gone) // large, and not current any more below
	next(over)
	r, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpRestore, ID: last.ID, Base: last.Rev, RestoreRev: huge.Rev}}})
	if err != nil {
		t.Fatal(err)
	}
	last = r.Results[0].Entry
	want[api.Read{ID: last.ID, Rev: last.Rev}] = big
	next([]byte{})
	next(inline)
	backup(dir, 1) // only gone

	on := restored(t, s, a, dir)
	back, _ := sameHistory(t, d, on)
	check(back)

	again := restored(t, on.s, on, filepath.Join(t.TempDir(), "second"))
	third, _ := sameHistory(t, back, again)
	check(third)
	put(third, "a.bin", last.Rev, noise(api.MaxInline+2))
	check(third)
}

func TestRestoreKeepsMovesAndDeletions(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	do := func(d api.Drive, ops ...api.Op) []api.OpResult {
		t.Helper()
		r, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
		if err != nil {
			t.Fatal(err)
		}
		return r.Results
	}
	move := func(e api.Entry, to string) api.Entry {
		return do(d, api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to})[0].Entry
	}
	del := func(e api.Entry, base int64) api.Entry {
		return do(d, api.Op{Kind: api.OpDelete, ID: e.ID, Base: base})[0].Entry
	}

	first := save(t, d, "docs/a.txt", 0, text("one\n"))
	moved := move(move(first, "docs/b.txt"), "archive/b.txt")
	edited := save(t, d, "archive/b.txt", moved.Rev, text("two\n"))
	cased := move(save(t, d, "Readme.md", 0, text("read\n")), "README.md")
	inner := save(t, d, "proj/sub/y.txt", 0, text("y\n"))
	proj := do(d, api.Op{Kind: api.OpMkdir, Path: "proj"})[0].Entry
	move(proj, "done/proj")
	gone := save(t, d, "gone.txt", 0, text("gone\n"))
	back := save(t, d, "back.txt", 0, text("back\n"))
	save(t, d, "old/k.txt", 0, text("kept\n"))
	folder := do(d, api.Op{Kind: api.OpMkdir, Path: "old"})[0].Entry
	both := save(t, d, "c.txt", 0, text("c\n"))
	before := both.Rev // nothing is deleted yet
	trashed := del(gone, gone.Rev)
	del(folder, both.Rev)
	out := del(back, back.Rev)
	do(d, api.Op{Kind: api.OpRestore, ID: back.ID, Base: out.Rev})
	again := save(t, d, "gone.txt", 0, text("new\n"))
	r := do(d, api.Op{Kind: api.OpPut, Path: "c.txt", Base: both.Rev, Content: text("cc\n")},
		api.Op{Kind: api.OpMove, ID: both.ID, Base: both.Rev, To: "many/c.txt"},
		api.Op{Kind: api.OpMkdir, Path: "empty"})
	last := r[1].Entry.Rev

	b := restored(t, s, a, filepath.Join(t.TempDir(), "backup"))
	is, _ := sameHistory(t, d, b)

	for _, p := range []string{"docs/a.txt", "docs/b.txt", "archive/b.txt", "docs", "Readme.md", "README.md", "proj", "done/proj", "gone.txt", "old", "c.txt", "many/c.txt"} {
		want, got := pastOf(t, d, api.HistoryOptions{Path: p}), pastOf(t, is, api.HistoryOptions{Path: p})
		if len(want) == 0 || !reflect.DeepEqual(want, got) {
			t.Errorf("history of %s was %+v\nis %+v", p, want, got)
		}
	}
	for id, want := range map[string]string{
		first.ID: "[put >archive/b.txt move docs/b.txt>archive/b.txt move docs/a.txt>docs/b.txt put >docs/a.txt]",
		cased.ID: "[move Readme.md>README.md put >Readme.md]",
		proj.ID:  "[move proj>done/proj mkdir >proj]",
		inner.ID: "[put >proj/sub/y.txt]", // a folder moves as one change
		gone.ID:  "[delete >gone.txt put >gone.txt]",
		back.ID:  "[restore >back.txt delete >back.txt put >back.txt]",
		both.ID:  "[move c.txt>many/c.txt put >c.txt put >c.txt]",
	} {
		var got []string
		for _, c := range pastOf(t, is, api.HistoryOptions{ID: id}) {
			got = append(got, fmt.Sprintf("%s %s>%s", c.Kind, c.From, c.Entry.Path))
		}
		if fmt.Sprint(got) != want {
			t.Errorf("history of %s is %v, want %s", id, got, want)
		}
	}
	paths := func(opt api.ListOptions) string {
		var all []string
		for _, e := range listed(t, is, opt) {
			all = append(all, e.Path)
		}
		return fmt.Sprint(all)
	}
	for _, c := range []struct {
		opt  api.ListOptions
		want string
	}{
		{api.ListOptions{}, "[README.md archive archive/b.txt back.txt docs done done/proj done/proj/sub done/proj/sub/y.txt empty gone.txt many many/c.txt]"},
		{api.ListOptions{AsOf: before}, "[README.md archive archive/b.txt back.txt c.txt docs done done/proj done/proj/sub done/proj/sub/y.txt gone.txt old old/k.txt]"},
		{api.ListOptions{AsOf: first.Rev}, "[docs docs/a.txt]"},
		{api.ListOptions{Deleted: true}, "[gone.txt old]"},
	} {
		if got := paths(c.opt); got != c.want {
			t.Errorf("%+v lists %s, want %s", c.opt, got, c.want)
		}
	}
	for p, id := range map[string]string{"archive/b.txt": first.ID, "README.md": cased.ID, "done/proj/sub/y.txt": inner.ID, "back.txt": back.ID, "gone.txt": again.ID, "many/c.txt": both.ID} {
		if e, err := is.Stat(bg, p); err != nil || e.ID != id {
			t.Errorf("%s is %+v %v, want id %s", p, e, err, id)
		}
	}
	if again.ID == gone.ID || edited.ID != first.ID {
		t.Error("a new file took an old id, or an edit changed one")
	}

	// Revs from before the restore still serve as Base and RestoreRev.
	up := do(is, api.Op{Kind: api.OpRestore, ID: gone.ID, Base: trashed.Rev, To: "found.txt"})[0].Entry
	if up.ID != gone.ID || up.Path != "found.txt" || up.Rev <= last+1 {
		t.Errorf("brought back %+v", up)
	}
	reads(t, is, up.ID, up.Rev, []byte("gone\n"))
	old := do(is, api.Op{Kind: api.OpRestore, ID: first.ID, Base: edited.Rev, RestoreRev: first.Rev})[0].Entry
	if old.ID != first.ID || old.Path != "archive/b.txt" {
		t.Errorf("went back to %+v", old)
	}
	reads(t, is, old.ID, old.Rev, []byte("one\n"))
}

func TestRestoreKeepsWhoAndWhen(t *testing.T) {
	at := time.Date(2019, 3, 4, 5, 6, 7, 123456789, time.UTC)
	c := &clock{at: at}
	s, a, d := owned(t, t.TempDir(), c.now)
	defer s.Close()
	_, bot := agent(t, a, d, "", 0)
	old := time.Date(1961, 4, 12, 6, 7, 0, 5, time.UTC)
	fine := time.Date(2001, 2, 3, 4, 5, 6, 987654321, time.UTC)
	then := time.Date(2010, 6, 7, 8, 9, 10, 0, time.FixedZone("", 5*3600+1800))
	commit := func(by api.Drive, req api.CommitRequest) (api.Commit, api.Entry) {
		t.Helper()
		c.add(time.Hour + time.Nanosecond)
		req.Key = api.NewKey()
		r, err := by.Commit(bg, req)
		if err != nil {
			t.Fatal(err)
		}
		got, err := by.CommitAt(bg, r.Seq)
		if err != nil || !got.Time.Equal(c.now()) || got.Message != req.Message || got.Actor.Session != req.Session {
			t.Fatalf("%+v %v", got, err)
		}
		return got, r.Results[0].Entry
	}
	put := func(p string, base int64, s string, mod *time.Time) []api.Op {
		return []api.Op{{Kind: api.OpPut, Path: p, Base: base, Content: text(s), ModTime: mod, Exec: true}}
	}
	first, one := commit(d, api.CommitRequest{Message: "première\n\nligne — 日本語\n", Ops: put("a.txt", 0, "one", &old),
		Past: &api.Past{Author: "Grace Ｈopper", Email: "grace@example.com", Time: then, ID: "abc123"}})
	second, two := commit(bot, api.CommitRequest{Message: "bot\nwhy: ütf", Session: "sess-✓", Reads: []api.Read{{ID: one.ID, Rev: one.Rev}}, Ops: put("a.txt", one.Rev, "two", &fine)})
	undo, back := commit(d, api.CommitRequest{Message: "undo", Undoes: []int64{second.Seq}, Ops: put("a.txt", two.Rev, "one", nil)})
	edited := c.now()
	_, moved := commit(bot, api.CommitRequest{Session: "s2", Ops: []api.Op{{Kind: api.OpMove, Path: "a.txt", To: "dir/b.txt", Base: back.Rev}}})

	check := func(on *Account) {
		t.Helper()
		is, _ := sameHistory(t, d, on)
		for _, want := range []api.Commit{first, second, undo} {
			got, err := is.CommitAt(bg, want.Seq)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("commit was %+v\nis %+v %v", want, got, err)
			}
		}
		one1, _ := is.CommitAt(bg, first.Seq)
		two1, _ := is.CommitAt(bg, second.Seq)
		if p := one1.Past; p == nil || p.Author != "Grace Ｈopper" || p.Email != "grace@example.com" || p.ID != "abc123" || p.Time.Format(time.RFC3339) != "2010-06-07T08:09:10+05:30" {
			t.Errorf("past is %+v", p)
		}
		if w := two1.Actor; w.Name != "Ada" || w.Label != "agent" || w.Kind != api.AgentToken || w.Session != "sess-✓" || len(two1.Reads) != 1 || two1.Reads[0] != (api.Read{ID: one.ID, Rev: one.Rev}) {
			t.Errorf("agent commit is %+v", two1)
		}
		if u, _ := is.CommitAt(bg, undo.Seq); !reflect.DeepEqual(u.Undoes, []int64{second.Seq}) || u.Actor.Label != "laptop" || u.Actor.Kind != api.DeviceToken {
			t.Errorf("undo is %+v", u)
		}
		past := pastOf(t, is, api.HistoryOptions{ID: one.ID})
		if len(past) != 4 {
			t.Fatalf("%d changes", len(past))
		}
		for i, mod := range []time.Time{edited, edited, fine, old} { // newest first; the move keeps the edit's
			if !past[i].Entry.ModTime.Equal(mod) || !past[i].Entry.Exec {
				t.Errorf("change %d: %+v, want ModTime %v", i, past[i].Entry, mod)
			}
		}
		if born := past[len(past)-1].Time; !born.Equal(first.Time) {
			t.Errorf("created %v, want %v", born, first.Time)
		}
		if e, err := is.StatID(bg, one.ID); err != nil || e.Path != moved.Path || !e.ModTime.Equal(edited) {
			t.Errorf("now %+v %v", e, err)
		}
	}
	check(restored(t, s, a, filepath.Join(t.TempDir(), "backup")))

	backup, to := filepath.Join(t.TempDir(), "backup"), filepath.Join(t.TempDir(), "new")
	if _, err := s.Backup(bg, backup, false); err != nil {
		t.Fatal(err)
	}
	if lost, err := Restore(bg, backup, to, RestoreOptions{End: EndAll}); err != nil || lost != 0 {
		t.Fatal(lost, err)
	}
	r := open(t, to)
	defer r.Close()
	token, err := r.Issue(bg, first.Actor.User, api.TokenRequest{Label: "new machine", Kind: api.DeviceToken})
	if err != nil {
		t.Fatal(err)
	}
	on, err := r.Account(token.Secret, "")
	if err != nil {
		t.Fatal(err)
	}
	check(on)
}
