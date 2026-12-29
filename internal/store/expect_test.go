package store

import (
	"errors"
	"fmt"
	"path"
	"sync"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func expecting(e api.Entry) api.Op { return api.Op{Kind: api.OpExpect, ID: e.ID, Path: e.Path} }

func entry(t *testing.T, d api.Drive, p string) api.Entry {
	t.Helper()
	e, err := d.Stat(bg, p)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func refusedAt(t *testing.T, err error, code api.Code, op int) *api.Error {
	t.Helper()
	var refusal *api.Error
	if !errors.As(err, &refusal) || refusal.Code != code || refusal.Op != op {
		t.Fatalf("got %v, want %s at op %d", err, code, op)
	}
	return refusal
}

func TestUploadsRacingRenamesLandWhereTheFolderIs(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	save(t, d, "trip/first", 0, text("first"))
	id := entry(t, d, "trip").ID
	const writers, files, renames = 4, 15, 40
	var group sync.WaitGroup
	for w := range writers {
		group.Go(func() {
			for f := range files {
				name := fmt.Sprintf("%d-%d", w, f)
				// Each refusal needs a rename since the look, so this many tries are enough.
				for try := 0; ; try++ {
					e, err := d.StatID(bg, id)
					if err == nil {
						err = commitOps(d, expecting(e), put(e.Path+"/"+name, text(name)))
					}
					if err == nil {
						break
					}
					if api.CodeOf(err) != api.CodeStale || try > renames {
						t.Error(name, try, err)
						return
					}
				}
			}
		})
	}
	group.Go(func() {
		for i := range renames {
			e, err := d.StatID(bg, id)
			if err == nil {
				err = commitOps(d, api.Op{Kind: api.OpMove, ID: id, Base: e.Rev, To: fmt.Sprintf("trip %d", i)})
			}
			if err != nil {
				t.Error(err)
				return
			}
		}
	})
	group.Wait()

	// Replayed in order, every file went to where the folder was right then.
	where, puts := "", 0
	for after, more := int64(0), true; more; {
		page, err := d.Changes(bg, after, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range page.Changes {
			switch {
			case c.Entry.ID == id:
				where = c.Entry.Path
			case c.Kind == api.OpPut && path.Dir(c.Entry.Path) == where:
				puts++
			default:
				t.Fatalf("%s %s while the folder was %s", c.Kind, c.Entry.Path, where)
			}
		}
		after, more = page.Next, page.More
	}
	if want := 1 + writers*files; puts != want {
		t.Fatalf("%d files, want %d", puts, want)
	}
	sound(t, s)
}

func TestExpectAloneWakesNoWatcher(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	save(t, d, "in/first", 0, text("1"))
	in := entry(t, d, "in")
	before, err := d.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	_, changed, _ := s.hub.follow(d.(*Drive).n)
	if err := commitOps(d, expecting(in)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
		t.Fatal("watchers were woken")
	default:
	}
	page, err := d.Changes(bg, before.Seq, 0)
	if err != nil || len(page.Changes) != 0 {
		t.Fatal(page.Changes, err)
	}
	save(t, d, "in/second", 0, text("2"))
	select {
	case <-changed:
	default:
		t.Fatal("a change woke nobody, so this test shows nothing")
	}
}

func TestExpectSeesWhatItsOwnCommitMoved(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	save(t, d, "a/b/first", 0, text("1"))
	b := entry(t, d, "a/b")
	for _, from := range []string{"a", "a/b"} {
		e := entry(t, d, from)
		err := commitOps(d, api.Op{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: "away"}, expecting(b), put("a/b/late", text("x")))
		refusedAt(t, err, api.CodeStale, 1)
		if got := entry(t, d, "a/b"); got.ID != b.ID {
			t.Fatal("moved after a refusal", got)
		}
	}
}

func TestAskingAgainForAnExpectingChangeIsOneHold(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	save(t, d, "in/first", 0, text("1"))
	setRules(t, d, api.Rule{ID: "ask-first", Where: []string{"in/"}})
	_, bot := agent(t, a, d, "", 0)
	ops := []api.Op{expecting(entry(t, d, "in")), put("in/new", text("new"))}
	for range 2 {
		if err := commitOps(bot, ops...); api.CodeOf(err) != api.CodeHeld {
			t.Fatal(err)
		}
	}
	holds, err := d.Holds(bg)
	if err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}
	shown, err := d.Held(bg, holds[0].ID)
	if err != nil || len(shown.Commits) != 1 || len(shown.Commits[0].Ops) != 1 || shown.Commits[0].Ops[0].Kind != api.OpPut {
		t.Fatalf("%+v %v", shown.Commits, err)
	}
	settle(t, d, holds[0].ID, api.HoldResult{Applied: 1})
	entry(t, d, "in/new")
	sound(t, s)
}

func TestExpectInADraftLooksAtTheDraft(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	save(t, d, "in/first", 0, text("1"))
	in := entry(t, d, "in")
	_, on := drafted(t, a, d, "try")
	move(t, d, "in", "renamed on the drive")
	if err := commitOps(on, expecting(in), put("in/drafted", text("2"))); err != nil {
		t.Fatal(err)
	}
	refusedAt(t, commitOps(d, expecting(in)), api.CodeStale, 0)
	move(t, on, "in", "renamed in the draft")
	refusedAt(t, commitOps(on, expecting(in), put("in/late", text("3"))), api.CodeStale, 0)
	if _, err := on.Stat(bg, "in"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal(err)
	}
	sound(t, s)
}

func TestExpectFollowsARenamedScopeRoot(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	save(t, d, "in/first", 0, text("1"))
	_, bot := agent(t, a, d, "in", 0)
	in := entry(t, bot, "in")
	move(t, d, "in", "out")
	refusal := refusedAt(t, commitOps(bot, expecting(in), put("in/late", text("2"))), api.CodeStale, 0)
	if refusal.Current == nil || refusal.Current.ID != in.ID || refusal.Current.Path != "out" {
		t.Fatalf("%+v", refusal.Current)
	}
	if err := commitOps(bot, expecting(*refusal.Current), put("out/late", text("2"))); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Stat(bg, "in"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal(err)
	}
}

// A folder grant can open a draft of that folder, not a whole-drive draft.
func TestExpectInsideAFolderDraft(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	save(t, d, "in/sub/first", 0, text("1"))
	writer, folder := agent(t, a, d, "in", 0)
	draft, on := drafted(t, writer, folder, "try")
	if draft.Folder != "in" {
		t.Fatalf("wrong draft folder %q", draft.Folder)
	}
	sub := entry(t, on, "in/sub")
	move(t, on, "in/sub", "in/moved")
	refusal := refusedAt(t, commitOps(on, expecting(sub), put("in/sub/late", text("2"))), api.CodeStale, 0)
	if refusal.Current == nil || refusal.Current.ID != sub.ID || refusal.Current.Path != "in/moved" {
		t.Fatalf("%+v", refusal.Current)
	}
	if err := commitOps(on, expecting(*refusal.Current), put("in/moved/late", text("2"))); err != nil {
		t.Fatal(err)
	}
	if got := entry(t, on, "in/moved/late"); got.Parent != sub.ID {
		t.Fatal(got)
	}
	for _, path := range []string{"in/sub/late", "in/moved/late"} {
		if _, err := d.Stat(bg, path); api.CodeOf(err) != api.CodeNotFound {
			t.Fatal(path, err)
		}
	}
}
