package store

import (
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

func used(t *testing.T, s *Store) int64 {
	t.Helper()
	all, err := s.DriveUses(bg)
	if err != nil || len(all) != 1 {
		t.Fatal(all, err)
	}
	return all[0].Bytes
}

func TestQuota(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	info, _ := d.Info(bg)
	big, small := noise(100<<10), []byte("small")
	one := save(t, d, "a.bin", 0, send(t, d, big))
	save(t, d, "b.bin", 0, send(t, d, big)) // the same content takes no more space
	if got := used(t, s); got != 100<<10 {
		t.Fatal(got)
	}
	two := save(t, d, "a.bin", one.Rev, &api.Content{Size: 5, Inline: small})
	want := int64(100<<10 + 5)
	if got := used(t, s); got != want {
		t.Fatal("history counts too:", got)
	}
	if err := s.SetQuota(bg, info.ID, want+10); err != nil {
		t.Fatal(err)
	}
	put := func(content *api.Content) error {
		_, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "a.bin", Base: two.Rev, Content: content}}})
		return err
	}
	if err := put(&api.Content{Size: 11, Inline: []byte("eleven char")}); api.CodeOf(err) != api.CodeFull {
		t.Fatal(err)
	}
	more := noise(70 << 10)
	if err := d.PutBlock(bg, api.HashBlock(more), more); api.CodeOf(err) != api.CodeFull {
		t.Fatal(err)
	}
	if there, err := s.blobs.Has(bg, api.HashBlock(more), int64(len(more))); err != nil || there {
		t.Fatal("a refused block was stored:", err)
	}
	if got := used(t, s); got != want {
		t.Fatal("a refused commit was counted:", got)
	}
	if err := put(&api.Content{Size: 3, Inline: []byte("fit")}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Verify(bg, true); err != nil || len(got.Problems) > 0 {
		t.Fatal(got, err)
	}
	if err := s.SetQuota(bg, "drv_nothing", 1); api.CodeOf(err) != api.CodeNotFound {
		t.Fatal(err)
	}
}

func TestNearlyFullDisk(t *testing.T) {
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	e := save(t, d, "a.txt", 0, &api.Content{Size: 1, Inline: []byte("x")})
	req := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpPut, Path: "b.txt", Content: &api.Content{Size: 1, Inline: []byte("y")}}}}
	first, err := d.Commit(bg, req)
	if err != nil {
		t.Fatal(err)
	}
	s.spare.mu.Lock()
	s.spare.full, s.spare.at = true, time.Now().Add(time.Hour)
	s.spare.mu.Unlock()
	if again, err := d.Commit(bg, req); err != nil || again.Seq != first.Seq {
		t.Fatal("a repeated request was not answered:", err)
	}
	req.Key = api.NewKey()
	if _, err := d.Commit(bg, req); api.CodeOf(err) != api.CodeFull {
		t.Fatal(err)
	}
	if err := d.PutBlock(bg, api.HashBlock([]byte("z")), []byte("z")); api.CodeOf(err) != api.CodeFull {
		t.Fatal(err)
	}
	if _, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{{Kind: api.OpDelete, ID: e.ID, Base: e.Rev}}}); err != nil {
		t.Fatal("nothing can be deleted:", err)
	}
}
