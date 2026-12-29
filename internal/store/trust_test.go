package store

import (
	"fmt"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestTokens(t *testing.T) {
	t.Parallel()
	apitest.RunTokens(t, func(t *testing.T) apitest.Tokens {
		s, a, d := owned(t, t.TempDir(), nil)
		t.Cleanup(func() { s.Close() })
		info, err := d.Info(bg)
		if err != nil {
			t.Fatal(err)
		}
		return apitest.Tokens{Owner: a, Drive: info.ID, SignIn: func(t *testing.T, secret string) api.Account { return s.signedIn(t, secret) }}
	})
}

// narrowed makes a token for a folder of the drive with what a has.
func narrowed(t *testing.T, s *Store, a *Account, drive, folder string, kind api.TokenKind) *Account {
	t.Helper()
	made, err := a.CreateToken(bg, api.TokenRequest{Label: "for " + folder, Kind: kind, Grants: []api.Grant{{Drive: drive, Folder: folder, Write: true}}})
	if err != nil {
		t.Fatal(err)
	}
	return s.signedIn(t, made.Secret)
}

func move(t *testing.T, d api.Drive, from, to string) {
	t.Helper()
	e, err := d.Stat(bg, from)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpMove, ID: e.ID, Base: e.Rev, To: to}}}); err != nil {
		t.Fatal(err)
	}
}

func TestNarrowedTokenReadsNoMoreThanItsMaker(t *testing.T) {
	t.Parallel()
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, _ := d.Info(bg)
	old := save(t, d, "secret/x/y/f", 0, send(t, d, []byte("PASSWORD")))
	save(t, d, "secret/x/y/f", old.Rev, send(t, d, []byte("clean")))
	save(t, d, "team/a", 0, send(t, d, []byte("a")))
	move(t, d, "secret/x", "team/x")

	bot := narrowed(t, s, a, info.ID, "team", api.AgentToken)
	sub := narrowed(t, s, bot, info.ID, "team/x", api.AgentToken)
	subsub := narrowed(t, s, sub, info.ID, "team/x/y", api.SandboxToken)
	whole, err := subsub.CreateToken(bg, api.TokenRequest{Label: "same", Kind: api.SandboxToken})
	if err != nil {
		t.Fatal(err)
	}
	draft, err := a.CreateDraft(bg, info.ID, api.DraftRequest{Name: "d", Folder: "team/x"})
	if err != nil {
		t.Fatal(err)
	}
	drafted := narrowed(t, s, bot, draft.ID, "", api.AgentToken)
	deeper, err := a.CreateDraft(bg, info.ID, api.DraftRequest{Name: "e", Folder: "team/x/y"})
	if err != nil {
		t.Fatal(err)
	}
	draftedSub := narrowed(t, s, sub, deeper.ID, "", api.AgentToken)

	for name, who := range map[string]struct {
		a     *Account
		drive string
	}{
		"bot": {bot, info.ID}, "sub": {sub, info.ID}, "subsub": {subsub, info.ID}, "inherited": {s.signedIn(t, whole.Secret), info.ID},
		"draft token of bot": {drafted, draft.ID}, "draft token of sub": {draftedSub, deeper.ID}, "bot in draft": {bot, draft.ID}, "sub in draft": {sub, draft.ID},
	} {
		open, err := who.a.Open(bg, who.drive)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := open.Manifest(bg, old.ID, old.Rev); api.CodeOf(err) != api.CodeNotFound || err == nil {
			t.Errorf("%s reads the file from before its folder came to team: %v", name, err)
		}
		if _, err := open.Manifest(bg, old.ID, 0); err != nil {
			t.Errorf("%s does not read the file as it is: %v", name, err)
		}
		history, err := open.History(bg, api.HistoryOptions{ID: old.ID})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, c := range history.Changes {
			if c.Seq <= old.Rev+1 {
				t.Errorf("%s sees change %d, made in secret", name, c.Seq)
			}
		}
	}

	// A person who moves the folder out of team takes it from what team made.
	move(t, d, "team/x", "secret/x")
	for name, who := range map[string]*Account{"sub": sub, "subsub": subsub} {
		if _, err := who.Open(bg, info.ID); err == nil || api.CodeOf(err) != api.CodeNotFound {
			t.Errorf("%s follows its folder out of team: %v", name, err)
		}
	}
}

func TestHoldDoesNotTellWhatTheMakerDeleted(t *testing.T) {
	t.Parallel()
	s, a, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, _ := d.Info(bg)
	var ops []api.Op
	for _, folder := range []string{"", "one/", "two/", "three/"} {
		for i := range 100 {
			ops = append(ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("%sf%03d", folder, i), Content: send(t, d, []byte("x"))})
		}
	}
	if _, err := d.Commit(bg, api.CommitRequest{Key: "files", Ops: ops}); err != nil {
		t.Fatal(err)
	}
	remove := func(who *Account, folder string, from, n int) error {
		t.Helper()
		open, err := who.Open(bg, info.ID)
		if err != nil {
			t.Fatal(err)
		}
		var ops []api.Op
		for i := from; i < from+n; i++ {
			e, err := open.Stat(bg, fmt.Sprintf("%s/f%03d", folder, i))
			if err != nil {
				t.Fatal(err)
			}
			ops = append(ops, api.Op{Kind: api.OpDelete, ID: e.ID, Base: e.Rev})
		}
		_, err = open.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: ops})
		return err
	}
	held := func(err error) bool { return err != nil && api.CodeOf(err) == api.CodeHeld }

	maker, _ := made(t, a, "agent", api.AgentToken)
	allow := func(files int) {
		t.Helper()
		holds, err := d.Holds(bg)
		if err != nil || len(holds) != 1 {
			t.Fatal(holds, err)
		}
		settle(t, d, holds[0].ID, api.HoldResult{Applied: 1, Files: files})
	}
	if err := remove(maker, "three", 0, 15); err != nil {
		t.Fatal(err)
	}
	// What a box that sees less is told does not depend on the 15 above.
	first := narrowed(t, s, maker, info.ID, "one", api.SandboxToken)
	if err := remove(first, "one", 0, 12); err != nil {
		t.Fatalf("the box was held because of what its maker deleted: %v", err)
	}
	// More boxes do not make more room.
	second := narrowed(t, s, maker, info.ID, "two", api.SandboxToken)
	if err := remove(second, "two", 0, 9); !held(err) {
		t.Fatalf("two boxes deleted 21: %v", err)
	}
	allow(9)
	// And what boxes delete counts against the maker.
	if err := remove(second, "two", 10, 5); err != nil {
		t.Fatal(err)
	}
	if err := remove(maker, "three", 20, 1); !held(err) {
		t.Fatalf("the maker deleted 16 and a box 5: %v", err)
	}
	allow(1)
	// One that sees what the maker sees still counts with it.
	if err := remove(maker, "three", 40, 15); err != nil {
		t.Fatal(err)
	}
	same, _ := made(t, maker, "same", api.SandboxToken)
	if err := remove(same, "two", 30, 6); !held(err) {
		t.Fatalf("a box with all of the maker's access started over: %v", err)
	}
}
