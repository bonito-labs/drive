package cli

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/bonito-labs/drive/internal/api"
)

// Progress and the final count both exclude operations with no new revision.
func TestPutProgressExcludesUnchanged(t *testing.T) {
	r := newRig(t)
	old := r.write("same", "a")
	s := sending{Drive: r.drive}
	result, err := s.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpPut, Path: "same", Base: old.Rev, Content: &api.Content{Size: 1, Inline: []byte("a")}},
		{Kind: api.OpPut, Path: "new", Content: &api.Content{Size: 1, Inline: []byte("b")}},
	}})
	if err != nil || len(result.Results) != 2 || result.Results[0].Outcome != api.Unchanged || result.Results[1].Outcome != api.Applied {
		t.Fatal("expected one unchanged and one new file:", result, err)
	}
	if saved, sent := s.files.Load(), s.bytes.Load(); saved != 1 || sent != 2 {
		t.Errorf("got %d files saved and %d bytes sent, want 1 and 2", saved, sent)
	}
}

// The second batch reaches the drive. The reply does not, and retries
// with the same key cannot get through.
type offlineAfterSave struct {
	api.Drive
	key     string
	retries int
}

func (d *offlineAfterSave) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if len(req.Ops) == maxFilesPerCommit {
		return d.Drive.Commit(ctx, req)
	}
	if d.key == "" {
		d.key = req.Key
		if _, err := d.Drive.Commit(ctx, req); err != nil {
			return api.CommitResult{}, err
		}
		return api.CommitResult{}, api.Errorf(api.CodeUnavailable, "Reply lost. Check whether the change was saved.")
	}
	if d.key != req.Key {
		return api.CommitResult{}, api.Errorf(api.CodeInvalid, "Changed commit key.")
	}
	d.retries++
	return api.CommitResult{}, api.Errorf(api.CodeUnavailable, "Cannot reach the server.")
}

func TestPutFolderKeepsUnknownOutcomeAcrossRetries(t *testing.T) {
	dir, _ := partialFiles(t, maxFilesPerCommit+1)
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		drive := &offlineAfterSave{Drive: r.drive}
		r.drive = drive
		r.partial(ExitFailed, func() string { return r.listedAs(maxFilesPerCommit) },
			[]string{"500 files were uploaded before this.", "Cannot reach the server.", "An earlier attempt may have saved this batch. Check the drive before trying again."},
			"put", "-r", dir)
		if drive.retries == 0 || r.read("up/f500") != "." {
			t.Fatal("the last file must have reached the drive before the failed retries")
		}
	})
}
