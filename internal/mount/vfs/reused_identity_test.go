package vfs

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestReusedNameFollowsEntriesAcrossReopen(t *testing.T) {
	const old, moved = "order.txt", "print-order.txt"
	m := apitest.NewMem("team")
	a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
	a.do(a.save(old, "400 matte"))
	a.flush()
	b.waitRead(old, "400 matte")
	// When both changes come in one commit, the moved file can
	// already have its new contents when it leaves the old name.
	time.Sleep(2 * readTime) // let the old read finish before the move arrives
	seq := a.seq(m)
	func() {
		a.fs.order.Lock()
		defer a.fs.order.Unlock()
		a.do(a.move(old, moved))
		a.do(a.save(moved, "1400 matte"))
	}()
	a.flush()
	if a.seq(m) != seq+1 {
		t.Fatal("expected the move and edit in one commit")
	}
	b.waitRead(moved, "1400 matte")
	b.do(b.save(old, "400 foil"))
	b.flush()
	a.waitRead(old, "400 foil")
	// Closing before the first status request must not lose the pair.
	b.do(b.fs.Close())
	b.fs = nil
	b.open()

	type pair struct {
		Path     string `json:"path"`
		ID       string `json:"id"`
		Rev      int64  `json:"rev"`
		Moved    string `json:"moved"`
		MovedID  string `json:"moved_id"`
		MovedRev int64  `json:"moved_rev"`
	}
	pairs := func() []pair {
		t.Helper()
		seq := b.seq(m)
		b.waitFor("status at current sequence", func() bool { return b.fs.Status().Seq == seq })
		data, err := json.Marshal(b.fs.Status())
		b.do(err)
		var s struct {
			Reused []pair `json:"reused"`
		}
		b.do(json.Unmarshal(data, &s))
		return s.Reused
	}
	fresh, err := b.drive.Stat(bg, old)
	b.do(err)
	original, err := b.drive.Stat(bg, moved)
	b.do(err)
	want := pair{old, fresh.ID, fresh.Rev, moved, original.ID, original.Rev}
	if got := pairs(); len(got) != 1 || got[0] != want {
		t.Fatalf("first status after reopening: got %+v, want %+v", got, want)
	}

	a.do(a.save(moved, "1500 matte"))
	a.flush()
	updated, err := b.drive.Stat(bg, moved)
	b.do(err)
	want.MovedRev = updated.Rev
	if got := pairs(); len(got) != 1 || got[0] != want {
		t.Fatalf("after another revision: got %+v, want %+v", got, want)
	}

	// A new file with the same path and bytes is unrelated to the pair.
	b.do(b.fs.Close())
	b.fs = nil
	a.do(a.remove(moved))
	a.flush()
	a.do(a.save(moved, "1500 matte"))
	a.flush()
	replacement, err := a.drive.Stat(bg, moved)
	a.do(err)
	if replacement.ID == original.ID || replacement.CID != updated.CID {
		t.Fatal("control must replace the entry with identical content")
	}
	b.open()
	if got := pairs(); len(got) != 0 {
		t.Fatalf("review points at a replacement: %+v", got)
	}
	equal(t, "after replacement", b.tree(), map[string]string{old: "400 foil", moved: "1500 matte"})
}
