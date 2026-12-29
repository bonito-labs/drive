package store

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestDraftIsADrive(t *testing.T) {
	t.Parallel()
	apitest.RunDraft(t, func(t *testing.T) apitest.Open {
		return onDrive(fresh(t), func(boss *Account, drive string) string {
			d, err := boss.CreateDraft(bg, drive, api.DraftRequest{Name: "try"})
			if err != nil {
				t.Fatal(err)
			}
			return d.ID
		})
	})
}

func init() { updateStep = 300 } // so that tests see an update in several steps

// TestDraftsInSteps is what internal/server also checks over HTTP.
func TestDraftsInSteps(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	t.Parallel()
	apitest.RunDrafts(t, func(t *testing.T) (string, apitest.SignIn) {
		s := fresh(t)
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		owner, err := s.Setup(bg, "Boss", "setup")
		must(err)
		boss := s.signedIn(t, owner.Secret)
		drive, err := boss.CreateDrive(bg, "test")
		must(err)
		known := map[string]bool{}
		return drive.ID, func(t *testing.T, who api.Actor, role api.Role, grants ...api.Grant) api.Account {
			if !known[who.User] {
				known[who.User] = true
				_, err := s.AddUser(bg, api.User{ID: who.User, Name: who.Name})
				must(err)
				if role != "" {
					must(boss.SetMember(bg, drive.ID, who.User, role))
				}
			}
			token, err := s.Issue(bg, who.User, api.TokenRequest{Label: cmp.Or(who.Label, who.Name), Kind: cmp.Or(who.Kind, api.DeviceToken), Grants: grants})
			must(err)
			a, err := s.Account(token.Secret, who.Session)
			must(err)
			return a
		}
	})
}

// A key that a waiting delete has cannot accept a draft.
func TestAcceptWithTheKeyOfAHold(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), time.Now)
	defer s.Close()
	for i := range 25 {
		save(t, d, fmt.Sprintf("docs/%d.txt", i), 0, send(t, d, []byte("a")))
	}
	info, err := d.Info(bg)
	if err != nil {
		t.Fatal(err)
	}
	folder, err := d.Stat(bg, "docs")
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Commit(bg, api.CommitRequest{Key: "same", Deletes: api.GuardHold, Ops: []api.Op{{Kind: api.OpDelete, ID: folder.ID, Base: info.Seq}}})
	if api.CodeOf(err) != api.CodeHeld {
		t.Fatal(err)
	}
	draft, on := drafted(t, a, d, "x")
	save(t, on, "b.txt", 0, send(t, on, []byte("b")))
	r, err := a.UpdateDraft(bg, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.AcceptDraft(bg, draft.ID, api.AcceptRequest{Key: "same", Seq: r.Seq, Base: r.Base}); api.CodeOf(err) != api.CodeKeyReused {
		t.Fatal(err)
	}
	if _, err := a.AcceptDraft(bg, draft.ID, api.AcceptRequest{Key: "other", Seq: r.Seq, Base: r.Base}); err != nil {
		t.Fatal(err)
	}
	holds, err := d.Holds(bg)
	if err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}
	if _, err := apitest.Settle(bg, d, holds[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Stat(bg, "docs/1.txt"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal(err)
	}
}

// enterDraft moves the store side of a run into a draft when it is time. From
// then on others keep changing the drive.
func (r *fzRun) enterDraft(step fzStep) error {
	if r.draftAt == 0 || step.Uid < r.draftAt {
		return nil
	}
	if r.parent == nil {
		d := r.d[fzFull].(*Drive)
		draft, err := d.by.CreateDraft(r.ctx, d.id, api.DraftRequest{Name: "try"})
		if err != nil {
			return err
		}
		if err := r.s.write(r.ctx, func(t *txn) error { // access to a folder is not access to a draft of more
			return t.exec(`INSERT INTO grants (token, drive, folder, path, write) SELECT token, (SELECT n FROM drives WHERE id = ?), folder, path, write FROM grants WHERE drive = ?`, draft.ID, d.n)
		}); err != nil {
			return err
		}
		r.parent, r.forked = d, draft.Seq
		for c := range r.d {
			if r.d[c], err = r.d[c].(*Drive).by.Open(r.ctx, draft.ID); err != nil {
				return err
			}
		}
	}
	return disturb(r.parent, rand.New(rand.NewPCG(uint64(step.Uid), 3)))
}

// disturb changes a drive in some way.
func disturb(d api.Drive, rng *rand.Rand) error {
	info, err := d.Info(bg)
	if err != nil {
		return err
	}
	page, err := d.List(bg, api.ListOptions{Recursive: true})
	if err != nil {
		return err
	}
	text := func() *api.Content {
		data := fmt.Appendf(nil, "%s disturbed %d\n", strings.Repeat("line\n", rng.IntN(4)), rng.IntN(1000))
		return &api.Content{Size: int64(len(data)), Inline: data}
	}
	op := api.Op{Kind: api.OpPut, Path: fmt.Sprintf("other%d", info.Seq), Content: text()}
	if e := fzPick(rng, page.Entries); e.ID != "" {
		op = api.Op{ID: e.ID, Base: e.Rev}
		switch x := rng.IntN(4); {
		case x < 2 && e.Kind == api.File:
			op.Kind, op.Content = api.OpPut, text()
		case x < 3:
			op.Kind, op.To = api.OpMove, fmt.Sprintf("moved%d", info.Seq)
		default:
			op.Kind, op.Base = api.OpDelete, info.Seq
			if e.Kind == api.File {
				op.Base = e.Rev
			}
		}
	}
	_, err = d.Commit(bg, api.CommitRequest{Key: fmt.Sprintf("disturb%d", info.Seq), Ops: []api.Op{op}, Deletes: api.GuardMeant})
	return err
}

func TestPurgeTakesDraftsAlong(t *testing.T) {
	c := newClock()
	s, a, d := owned(t, t.TempDir(), c.now)
	defer s.Close()
	old := noise(100_000)
	keep := save(t, d, "keep.bin", 0, send(t, d, old))
	draft, on := drafted(t, a, d, "try")
	save(t, on, "new.bin", 0, send(t, on, noise(100_000)))
	save(t, on, "keep.bin", keep.Rev, send(t, on, noise(100_000)))
	_, idle := drafted(t, a, d, "idle")
	c.add(31 * 24 * time.Hour)
	if _, err := s.Clean(bg); err != nil {
		t.Fatal(err)
	}
	if _, err := idle.Info(bg); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("an empty draft is there after a month: %v", err)
	}
	reads(t, on, keep.ID, keep.Rev, old)
	sound(t, s)
	if err := a.DropDraft(bg, draft.ID); err != nil {
		t.Fatal(err)
	}
	c.add(29 * 24 * time.Hour)
	if _, err := s.Clean(bg); err != nil {
		t.Fatal(err)
	}
	if err := a.ReopenDraft(bg, draft.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := on.Stat(bg, "new.bin"); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteDrive(bg, "Work"); err != nil {
		t.Fatal(err)
	}
	c.add(31 * 24 * time.Hour)
	if done, err := s.Clean(bg); err != nil || done.Blocks != 3 {
		t.Fatalf("%+v %v", done, err)
	}
	s.read(bg, func(q *conn) error {
		for _, table := range []string{"drives", "drafts", "drafted", "conflicts", "changes", "commits", "uses"} {
			var n int
			if _, err := q.get(`SELECT COUNT(*) FROM `+table, nil, &n); err != nil || n != 0 {
				t.Errorf("%s has %d rows left, %v", table, n, err)
			}
		}
		return nil
	})
}

// drafted makes a draft of a drive and opens it.
func drafted(t testing.TB, a *Account, d api.Drive, name string) (api.Draft, api.Drive) {
	t.Helper()
	draft, err := a.CreateDraft(bg, d.(*Drive).id, api.DraftRequest{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	on, err := a.Open(bg, draft.ID)
	if err != nil {
		t.Fatal(err)
	}
	return draft, on
}
