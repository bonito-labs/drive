package history

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestDiffBinaryBlockReuse(t *testing.T) {
	// Two raw frames, each one block of 0x00 or 0xff. Only their manifests are needed.
	const black = "bb9f8df61474d25e71fa00722318cd387396ca1736605e1248821cc0de3d3af8"
	const white = "cd3517473707d59c3d915b52a3e16213cadce80d9ffb2b4371958fb7acb51a08"
	framePair := func(rev int64, a, b string) *api.Manifest {
		blocks := []string{a, b}
		const size = 2 * api.BlockSize
		e := api.Entry{ID: "f1", Path: "frames.raw", Kind: api.File, Rev: rev, Size: size, CID: api.ContentID(size, blocks)}
		return &api.Manifest{Entry: e, Blocks: blocks}
	}
	original := framePair(1, black, white)
	swapped := framePair(2, white, black)
	repeated := framePair(3, black, black)
	d := newDrive(t)
	for _, tc := range []struct {
		from, to *api.Manifest
		kind     DiffKind
		want     string
	}{
		{original, swapped, BinaryDiff, "Changed, still 8.4 MB. 100% of the blocks in the second version also appear in the first."},
		{repeated, original, BinaryDiff, "Changed, still 8.4 MB. 50% of the blocks in the second version also appear in the first."},
		{original, original, SameDiff, "Nothing in it changed."},
	} {
		f, err := compare(t.Context(), d, tc.from, tc.to)
		if err != nil || f.Kind != tc.kind || f.Summary != tc.want || len(f.Hunks) != 0 || f.Added != 0 || f.Removed != 0 {
			t.Errorf("rev %d to %d: %v %+v", tc.from.Entry.Rev, tc.to.Entry.Rev, err, f)
		}
	}
}
