package store

import (
	"errors"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestCommitNeedsOnlyTheLostBlockAgain(t *testing.T) {
	t.Parallel()
	s, _, d := owned(t, t.TempDir(), nil)
	defer s.Close()
	data := noise(api.BlockSize + 1)
	content := send(t, d, data)
	lost := content.Blocks[0]
	check(t, s.write(bg, func(x *txn) error {
		return x.exec(`INSERT INTO lost (hash) VALUES (?)`, raw(lost))
	}))

	req := api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{put("big.bin", content)}}
	_, err := d.Commit(bg, req)
	var refusal *api.Error
	if !errors.As(err, &refusal) || refusal.Code != api.CodeMissing {
		t.Fatalf("want missing blocks, got %v", err)
	}
	if !slices.Equal(refusal.Blocks, []string{lost}) {
		t.Fatalf("want only %s missing, got %v", lost, refusal.Blocks)
	}
	check(t, d.PutBlock(bg, lost, data[:api.BlockSize]))
	result, err := d.Commit(bg, req)
	check(t, err)
	reads(t, d, result.Results[0].Entry.ID, 0, data)
}
