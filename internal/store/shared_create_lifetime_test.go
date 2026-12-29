package store

import (
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

func TestSharedCreateLifetime(t *testing.T) {
	for _, kind := range []api.OpKind{api.OpPut, api.OpMove, api.OpDelete} {
		t.Run(string(kind), func(t *testing.T) {
			s, _, d := owned(t, t.TempDir(), time.Now)
			defer s.Close()
			create := put("x", text("before"))
			original := apply(t, d, create)
			apply(t, d, create)
			checkSharedMarker(t, d, original, true)
			op := api.Op{Kind: kind, ID: original.ID, Base: original.Rev}
			switch kind {
			case api.OpPut:
				op.Content = text("after")
			case api.OpMove:
				op.To = "y"
			}
			next := apply(t, d, op)
			checkSharedMarker(t, d, original, false)
			if kind == api.OpDelete {
				trash, err := d.List(bg, api.ListOptions{Deleted: true})
				if err != nil || len(trash.Entries) != 1 || trash.Entries[0].ID != original.ID {
					t.Fatal(trash, err)
				}
			}
			r, err := history.Undo(bg, d, history.Selection{Seqs: []int64{next.Rev}}, history.Options{})
			if err != nil || len(r.Commits) != 1 {
				t.Fatal(r, err)
			}
			back, err := d.Stat(bg, "x")
			if err != nil || back.ID != original.ID || back.CID != original.CID || back.Rev <= next.Rev {
				t.Fatal(back, err)
			}
			apply(t, d, create)
			checkSharedMarker(t, d, original, false)
			checkSharedMarker(t, d, back, false)
			apply(t, d, api.Op{Kind: api.OpDelete, ID: back.ID, Base: back.Rev})
			fresh := apply(t, d, create)
			if fresh.ID == original.ID {
				t.Fatal("recreated file reused its old ID")
			}
			checkSharedMarker(t, d, fresh, false)
			apply(t, d, create)
			checkSharedMarker(t, d, fresh, true)
			checkSharedMarker(t, d, original, false)
		})
	}
}

func checkSharedMarker(t *testing.T, d api.Drive, e api.Entry, want bool) {
	t.Helper()
	drive := d.(*Drive)
	var found bool
	must(t, drive.s.read(bg, func(q *conn) error {
		var one int
		var err error
		found, err = q.get(`SELECT 1 FROM keys WHERE drive = ? AND token = 'shared-create' AND key = ?`,
			[]any{drive.n, sharedKey(e)}, &one)
		return err
	}))
	if found != want {
		t.Fatalf("marker for %s = %t, want %t", sharedKey(e), found, want)
	}
}

func TestSharedCreateTrashedInSameCommit(t *testing.T) {
	s, a, d := owned(t, t.TempDir(), time.Now)
	defer s.Close()
	setRules(t, d, api.Rule{ID: "own", What: []api.Act{api.ActCreate}, Effect: api.RuleHold})
	_, bot := agent(t, a, d, "", 0)
	req, h := putAside(t, bot, put("dead", text("x")), api.Op{Kind: api.OpDelete, Path: "dead"}, put("live", text("y")))
	_, other := putAside(t, bot, req.Ops...)
	if h != other {
		t.Fatal("expected one hold")
	}
	settle(t, d, h, api.HoldResult{Applied: 1, Files: 1})
	done, err := bot.Commit(bg, req)
	must(t, err)
	checkSharedMarker(t, d, done.Results[0].Entry, false)
	checkSharedMarker(t, d, done.Results[2].Entry, true)
}
