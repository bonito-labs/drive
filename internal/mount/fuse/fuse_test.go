package fuse

import (
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/mount/fsys"
)

func TestQueueCoalescesAndBounds(t *testing.T) {
	q := newQueue(2)
	a, b := fsys.Event{Ino: 2}, fsys.Event{Parent: 1, Name: "x"}
	for _, ev := range []fsys.Event{a, b, a, b} {
		if !q.push(ev) {
			t.Fatalf("push %v dropped", ev)
		}
	}
	if q.push(fsys.Event{Ino: 3}) {
		t.Fatal("push beyond the limit was kept")
	}
	if got := q.take(); !slices.Equal(got, []fsys.Event{a, b}) {
		t.Fatalf("take = %v", got)
	}
	if !q.push(a) {
		t.Fatal("push after take dropped")
	}
}
