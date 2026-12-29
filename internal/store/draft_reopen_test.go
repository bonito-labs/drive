package store

import (
	"reflect"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func draftToAccept(t *testing.T, a *Account, id string) api.AcceptRequest {
	t.Helper()
	r, err := a.ReviewDraft(bg, id)
	must(t, err)
	return api.AcceptRequest{Key: api.NewKey(), Seq: r.Seq, Base: r.Base, Opening: r.Opening}
}

func TestDraftAcceptAfterReopen(t *testing.T) {
	s, owner, drive := owned(t, t.TempDir(), nil)
	defer s.Close()
	d, draft := drafted(t, owner, drive, "work")
	save(t, draft, "report", 0, send(t, draft, []byte("first")))
	old := draftToAccept(t, owner, d.ID)
	must(t, owner.DropDraft(bg, d.ID))
	must(t, owner.ReopenDraft(bg, d.ID))
	save(t, drive, "unrelated", 0, send(t, drive, []byte("note")))
	if _, err := owner.AcceptDraft(bg, d.ID, old); api.CodeOf(err) != api.CodeStale {
		t.Fatalf("accepted with a review from before the drop: %v", err)
	}
	if _, err := drive.Stat(bg, "report"); api.CodeOf(err) != api.CodeNotFound {
		t.Fatalf("changed the parent: %v", err)
	}
	now := draftToAccept(t, owner, d.ID)
	if now.Seq != old.Seq || now.Base != old.Base || now.Opening == old.Opening {
		t.Fatalf("only the opening should change: %+v to %+v", old, now)
	}
	first, err := owner.AcceptDraft(bg, d.ID, now)
	if err != nil || first.Accepted != 1 {
		t.Fatalf("fresh review: %+v, %v", first, err)
	}
	replay := func() {
		t.Helper()
		got, err := owner.AcceptDraft(bg, d.ID, now)
		if err != nil || !reflect.DeepEqual(got, first) {
			t.Fatalf("retry: %+v, %v, want %+v", got, err, first)
		}
	}
	must(t, owner.DropDraft(bg, d.ID))
	replay()
	must(t, owner.ReopenDraft(bg, d.ID))
	replay()
	changed := now
	changed.Opening = draftToAccept(t, owner, d.ID).Opening
	if _, err := owner.AcceptDraft(bg, d.ID, changed); api.CodeOf(err) != api.CodeKeyReused {
		t.Fatalf("same key, different opening: %v", err)
	}
}

func TestDraftAcceptAcrossPartialReview(t *testing.T) {
	s, owner, drive := owned(t, t.TempDir(), nil)
	defer s.Close()
	d, draft := drafted(t, owner, drive, "work")
	one := save(t, draft, "first", 0, send(t, draft, []byte("A")))
	save(t, draft, "second", 0, send(t, draft, []byte("B")))
	secret, _ := s.sign(t, api.Actor{User: "usr_bob", Name: "Bob"}, api.DeviceToken)
	bob := s.signedIn(t, secret)
	must(t, owner.SetMember(bg, d.Drive, "usr_bob", api.Editor))
	all := draftToAccept(t, owner, d.ID)
	part := draftToAccept(t, bob, d.ID)
	part.Only = []string{one.ID}
	if done, err := bob.AcceptDraft(bg, d.ID, part); err != nil || done.Accepted != 1 {
		t.Fatalf("first file: %+v, %v", done, err)
	}
	if done, err := owner.AcceptDraft(bg, d.ID, all); err != nil || done.Accepted != 1 || len(done.Left) != 0 {
		t.Fatalf("other file: %+v, %v", done, err)
	}

	save(t, draft, "third", 0, send(t, draft, []byte("C")))
	guarded := draftToAccept(t, owner, d.ID)
	must(t, owner.DropDraft(bg, d.ID))
	must(t, owner.ReopenDraft(bg, d.ID))
	if _, err := owner.AcceptDraft(bg, d.ID, guarded); api.CodeOf(err) != api.CodeStale {
		t.Fatalf("reopened after partial accept: %v", err)
	}
	legacy := api.AcceptRequest{Key: api.NewKey(), Seq: guarded.Seq, Base: guarded.Base}
	if done, err := owner.AcceptDraft(bg, d.ID, legacy); err != nil || done.Accepted != 1 {
		t.Fatalf("older client: %+v, %v", done, err)
	}
}

func TestDraftOpeningDistinguishesNamesAndRestores(t *testing.T) {
	s, owner, drive := owned(t, t.TempDir(), nil)
	defer s.Close()
	d, draft := drafted(t, owner, drive, "work")
	save(t, draft, "report", 0, send(t, draft, []byte("A")))
	old := draftToAccept(t, owner, d.ID)
	from := t.TempDir()
	_, err := s.Backup(bg, from, false)
	must(t, err)
	must(t, owner.DropDraft(bg, d.ID))
	_, replacement := drafted(t, owner, drive, "work")
	save(t, replacement, "report", 0, send(t, replacement, []byte("B")))
	if _, err := owner.AcceptDraft(bg, d.Drive+"/work", old); api.CodeOf(err) != api.CodeStale {
		t.Fatalf("another draft under the same name: %v", err)
	}
	for range 2 {
		dir := t.TempDir()
		_, err := Restore(bg, from, dir, RestoreOptions{})
		must(t, err)
		restored := open(t, dir)
		defer restored.Close()
		a := &Account{s: restored, token: owner.token}
		if _, err := a.AcceptDraft(bg, d.ID, old); api.CodeOf(err) != api.CodeStale {
			t.Fatalf("review from a different copy: %v", err)
		}
		old = draftToAccept(t, a, d.ID)
		if done, err := a.AcceptDraft(bg, d.ID, old); err != nil || done.Accepted != 1 {
			t.Fatalf("review after restore: %+v, %v", done, err)
		}
	}
}
