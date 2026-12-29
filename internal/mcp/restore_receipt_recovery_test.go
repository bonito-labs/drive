package mcp

import (
	"fmt"
	"io"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestRestoreReceiptRecovery(t *testing.T) {
	d, a := pair(t)
	const suffix = "/reports/january.txt"
	first := put(t, d, "work"+suffix, "draft")
	second := put(t, d, first.Path, "final")

	checkRevision := func(rev int64, text string) {
		t.Helper()
		r, err := api.OpenFile(t.Context(), d, first.ID, rev)
		if err != nil {
			t.Fatal(err)
		}
		want(t, r.Entry.ID, first.ID)
		want(t, r.Entry.Rev, rev)
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		want(t, string(data), text)
	}

	// Only the ancestor moves. Both revisions belong to the same file
	// under the same parent, even after another file takes its old path.
	restore := func(from, to string, rev int64, text string) int64 {
		t.Helper()
		old, moved := from+suffix, to+suffix
		a.ok("read", in{"path": old})
		a.ok("delete", in{"paths": []string{old}})
		a.ok("move", in{"from": from, "to": to})
		other := put(t, d, old, "replacement in "+from)
		if other.ID == first.ID {
			t.Fatal("the replacement must be a different file")
		}
		checkRevision(rev, text)

		reply := a.ok("restore", in{"path": old, "id": first.ID, "rev": rev})
		back, err := d.Stat(t.Context(), moved)
		if err != nil {
			t.Fatal(err)
		}
		want(t, back.ID, first.ID)
		want(t, back.Parent, first.Parent)
		want(t, back.Name, first.Name)
		info, err := d.Info(t.Context())
		if err != nil || back.Rev != other.Rev+1 || info.Seq != back.Rev {
			t.Fatalf("expected one commit after %d, got rev %d, seq %d, %v", other.Rev, back.Rev, info.Seq, err)
		}
		want(t, content(t, d, moved), text)
		checkRevision(rev, text)
		a.ok("read", in{"path": moved, "rev": rev, "offset": 0}, fmt.Sprintf("%s, rev %d,", moved, rev), "\n"+text+"\n")

		still, err := d.Stat(t.Context(), old)
		if err != nil {
			t.Fatal(err)
		}
		want(t, still.ID, other.ID)
		want(t, still.Rev, other.Rev)
		want(t, content(t, d, old), "replacement in "+from)

		receipt := fmt.Sprintf("Restored %s to the content of rev %d, as new rev %d.\n- %s: It came back from the trash.", back.Path, rev, back.Rev, back.Path)
		if reply != receipt {
			t.Errorf("restore at %s returned %q, want %q", old, reply, receipt)
		}
		return back.Rev
	}

	want(t, second.ID, first.ID)
	checkRevision(first.Rev, "draft")
	checkRevision(second.Rev, "final")
	draft := restore("work", "archive", first.Rev, "draft")
	checkRevision(draft, "draft")
	final := restore("archive", "vault", second.Rev, "final")
	checkRevision(first.Rev, "draft")
	checkRevision(second.Rev, "final")
	checkRevision(draft, "draft")
	checkRevision(final, "final")
}
