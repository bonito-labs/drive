package apitest

import (
	"context"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
	"github.com/bonito-labs/drive/internal/store"
)

type shareBeforeUndo struct {
	api.Drive
	share func()
}

func (d *shareBeforeUndo) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if d.share != nil {
		d.share()
		d.share = nil
	}
	return d.Drive.Commit(ctx, req)
}

func undoHarness(t *testing.T, driver string) *harness {
	h := &harness{T: t, ctx: t.Context()}
	if driver == "memory" {
		h.Drive = NewMem("test").Open(Grant{Actor: ada})
		return h
	}
	s, err := store.Open(t.TempDir(), store.Options{})
	h.want(err, nil)
	t.Cleanup(func() { s.Close() })
	token, err := s.Setup(h.ctx, ada.Name, "laptop")
	h.want(err, nil)
	a, err := s.Account(token.Secret, "")
	h.want(err, nil)
	info, err := a.CreateDrive(h.ctx, "test")
	h.want(err, nil)
	h.Drive, err = a.Open(h.ctx, info.ID)
	h.want(err, nil)
	return h
}

func TestSharedCreationUndo(t *testing.T) {
	for _, driver := range []string{"memory", "store"} {
		for _, path := range []string{"x", "folder/deep/x"} {
			t.Run(driver+"/"+path, func(t *testing.T) {
				ctx := t.Context()
				h := undoHarness(t, driver)
				op := put(path, "same", 0)
				file := h.must(op)[0].Entry
				sel := history.Selection{Seqs: []int64{file.Rev}}
				preview := func() history.Result {
					r, err := history.Undo(ctx, h, sel, history.Options{DryRun: true, Review: new(string)})
					h.want(err, nil)
					return r
				}
				old := preview()
				// Another request claims the same creation after review, without advancing the drive.
				d := &shareBeforeUndo{h, func() {
					h.want(h.must(op)[0].Outcome, api.Unchanged)
					h.want(h.seq(), file.Rev)
				}}
				r, err := history.Undo(ctx, d, sel, history.Options{Review: &old.Review, Deletes: api.GuardMeant})
				if api.CodeOf(err) != api.CodeStale || len(r.Commits)+len(r.Done) != 0 {
					t.Fatalf("stale review: %+v, %v", r, err)
				}
				h.want(h.seq(), file.Rev)
				h.want(h.read(path), "same")
				h.want(len(h.paths(api.ListOptions{Deleted: true})), 0)

				// A different creation still needs no confirmation.
				other := h.write("ordinary", "ok")
				r, err = history.Undo(ctx, h, history.Selection{Seqs: []int64{other.Rev}}, history.Options{})
				h.want(err, nil)
				h.want(len(r.Commits), 1)
				h.gone(other.Path)

				fresh := preview()
				if fresh.Review == old.Review || !slices.ContainsFunc(fresh.Done, func(s history.Step) bool {
					return s.ID == file.ID && s.SharedCreate
				}) {
					t.Fatalf("missing new review for shared file: %+v", fresh)
				}
				r, err = history.Undo(ctx, h, sel, history.Options{Review: &fresh.Review, Deletes: api.GuardMeant})
				h.want(err, nil)
				h.want(len(r.Commits), 1)
				h.gone(path)
			})
		}
	}
}
