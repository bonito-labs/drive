package chaos

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type lostHoldAnswer struct {
	api.Drive
	lost int
}

func (w *lostHoldAnswer) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	result, err := w.Drive.Commit(ctx, req)
	if api.CodeOf(err) == api.CodeHeld {
		w.lost++
		return api.CommitResult{}, errLost
	}
	return result, err
}

// Seed 1798262421: the agent misses both hold notices. The person sees
// the request and approves it after another writer has added a file.
func TestHeldDeleteLosesBothAnswers(t *testing.T) {
	ctx := t.Context()
	rec, clients, err := start(newMemory(""), Plan{Seed: 1798262421, Clients: 8})
	if err != nil {
		t.Fatal(err)
	}
	ann, bot := clients[0], clients[7]
	for _, c := range clients {
		c.d.(*network).calm = true
	}
	save := func(name string) {
		op := put("team/a/deep/"+name, 0)
		body := op.Content.Inline
		ann.commit(ctx, []api.Op{op}, [][]byte{body}, []string{strings.TrimSpace(string(body))}, nil)
	}
	for i := range 6 {
		save(fmt.Sprint(i))
	}
	last, ok := ann.stat(ctx, "team/a/deep/5")
	if !ok {
		t.Fatal("missing test file")
	}
	wire := &lostHoldAnswer{Drive: bot.d}
	bot.d = wire
	bot.commit(ctx, []api.Op{{Kind: api.OpDelete, ID: last.Parent, Base: last.Rev}}, [][]byte{nil}, nil, nil)
	bot.send(ctx)
	pending := bot.pending
	if wire.lost != 2 || pending == nil || bot.held || pending.Held {
		t.Fatalf("wanted two lost hold notices: %d lost, pending %v", wire.lost, pending != nil)
	}
	save("new.txt")
	ann.rng = rand.New(rand.NewPCG(247668, 100))
	ann.decide(ctx)
	bot.send(ctx)
	if pending.Result == nil || pending.Result.Results[0].Outcome != api.Unchanged {
		t.Fatalf("expected the folder to remain: %+v", pending.Result)
	}
	check := func(want string) {
		t.Helper()
		report, err := Check(ctx, ann.d, rec)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(report.Violations, "\n")
		if report.Current != 1 || report.InHistory != 6 || (got == "") != (want == "") || !strings.Contains(got, want) {
			t.Fatalf("%s: got %q, want %q", report, got, want)
		}
	}
	check("")
	pending.Req.Ops[0].Base--
	check("STALE: deleted team/a/deep/5")
	pending.Req.Ops[0].Base++
	// Lost answers and an unchanged result are not evidence of approval.
	delete(rec.reviewed, pending.Req.Key)
	check("team/a/deep is still there")
}
