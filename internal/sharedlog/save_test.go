package sharedlog

import (
	"slices"
	"strings"
	"testing"
)

func TestSaveListings(t *testing.T) {
	b := newCounted()
	l := connect(t, b, Options{})
	b.take()
	expect := func(want ...string) {
		t.Helper()
		var got []string
		for _, call := range b.take() {
			if prefix, ok := strings.CutPrefix(call, "list "); ok {
				got = append(got, prefix)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("listed %q, want %q", got, want)
		}
	}

	// Always look for snapshots and check the draft before removing it.
	save(t, l, 1, 1)
	expect(snapDir, snapDir)
	// Look for chunks once there is a snapshot to borrow them from.
	save(t, l, 2, 2)
	expect(snapDir, chunkDir, snapDir)
	// Check the source too when using its chunk.
	save(t, l, 3, 2)
	expect(snapDir, chunkDir, snapDir, snapDir)
}
