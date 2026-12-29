package chaos

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestHeldDeleteWithNewEmptyFolder(t *testing.T) {
	ctx := t.Context()
	rec, clients, err := start(newMemory(""), Plan{Seed: 1798258026, Clients: 2})
	if err != nil {
		t.Fatal(err)
	}
	ann, bot := clients[0], clients[1]
	for _, c := range clients {
		c.d.(*network).calm = true
	}
	for i := range 6 {
		op := put(fmt.Sprint("a/old/", i), 0)
		body := op.Content.Inline
		ann.commit(ctx, []api.Op{op}, [][]byte{body}, []string{strings.TrimSpace(string(body))}, nil)
	}
	last, ok := ann.stat(ctx, "a/old/5")
	if !ok {
		t.Fatal("missing file")
	}
	parent, ok := ann.stat(ctx, "a")
	if !ok {
		t.Fatal("missing folder")
	}
	bot.commit(ctx, []api.Op{{Kind: api.OpDelete, ID: parent.ID, Base: last.Rev}}, [][]byte{nil}, nil, nil)
	if !bot.held {
		t.Fatal("delete did not wait for approval")
	}
	pending := bot.pending
	bot.restart() // The client never receives the answer to the held request.
	for _, path := range []string{"a/deep", "a/other"} {
		ann.commit(ctx, []api.Op{{Kind: api.OpMkdir, Path: path}}, [][]byte{nil}, nil, nil)
	}
	holds, err := ann.d.Holds(ctx)
	if err != nil || len(holds) != 1 {
		t.Fatal(holds, err)
	}
	applied, err := apitest.Settle(ctx, ann.d, holds[0].ID, true)
	if err != nil || applied.Applied != 1 || applied.Files != 6 {
		t.Fatal(applied, err)
	}
	folder, err := ann.d.Stat(ctx, "a/deep")
	if err != nil || folder.Kind != api.Folder || folder.Rev <= last.Rev {
		t.Fatal(folder, err)
	}
	check := func(want string) {
		t.Helper()
		report, err := Check(ctx, ann.d, rec)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(report.Violations, "\n")
		if report.InHistory != 6 || (got == "") != (want == "") || !strings.Contains(got, want) {
			t.Fatalf("%s, got %q, want %q", report, got, want)
		}
	}
	check("")
	// If the request already covered a/deep, only a/other can stay.
	pending.Req.Ops[0].Base = folder.Rev
	check("a/deep is still there and did not change")
	// If the request missed the last file, deleting a/old lost a newer edit.
	pending.Req.Ops[0].Base = last.Rev - 1
	check("STALE: deleted folder a/old")
}
