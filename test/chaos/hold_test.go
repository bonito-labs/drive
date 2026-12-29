package chaos

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type interruptedHold struct {
	api.Drive
	edit     func()
	scenario string
	err      error
}

func (d *interruptedHold) Held(ctx context.Context, id string) (api.HeldDetail, error) {
	if d.scenario == "stale preview" {
		d.err = api.Errorf(api.CodeStale, "Cannot show the hold.")
		return api.HeldDetail{}, d.err
	}
	return d.Drive.Held(ctx, id)
}

func (d *interruptedHold) SettleHold(ctx context.Context, id string, approve bool, mark string) (api.HoldResult, error) {
	if d.scenario == "unchanged preview" || d.scenario == "stale refusal" && !approve {
		d.err = api.Errorf(api.CodeStale, "Nothing changed.")
		return api.HoldResult{}, d.err
	}
	d.edit()
	result, err := d.Drive.SettleHold(ctx, id, approve, mark)
	d.err = err
	if d.scenario == "applied despite stale" {
		result.Applied++
	}
	return result, err
}

// Seed 247668: a save between a preview and a yes changes what would be deleted.
func TestStaleHoldDecision(t *testing.T) {
	for _, scenario := range []string{"changed preview", "unchanged preview", "stale refusal", "stale preview", "applied despite stale"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, m := t.Context(), newMemory("")
			rec, clients, err := start(m, Plan{Seed: 247668, Clients: 2})
			if err != nil {
				t.Fatal(err)
			}
			ann, bot := clients[0], clients[1]
			for _, c := range clients {
				c.d.(*network).calm = true
			}
			save := func(path string, base int64) {
				op := put(path, base)
				body := op.Content.Inline
				ann.commit(ctx, []api.Op{op}, [][]byte{body}, []string{strings.TrimSpace(string(body))}, nil)
			}
			for i := range 6 {
				save(fmt.Sprint("x/", i), 0)
			}
			last, ok := ann.stat(ctx, "x/5")
			if !ok {
				t.Fatal("missing file before the delete")
			}
			bot.commit(ctx, []api.Op{{Kind: api.OpDelete, ID: last.Parent, Base: last.Rev}}, [][]byte{nil}, nil, nil)
			if !bot.held {
				t.Fatal("delete did not wait for approval")
			}
			d := &interruptedHold{Drive: ann.d, scenario: scenario, edit: func() { save(last.Path, last.Rev) }}
			ann.d = d
			if scenario == "stale refusal" {
				ann.rng = rand.New(rand.NewPCG(1, 100)) // first decision is no
			}
			ann.decide(ctx)
			ann.d = d.Drive
			if api.CodeOf(d.err) != api.CodeStale {
				t.Fatalf("expected a stale decision, got %v", d.err)
			}
			if holds, err := ann.d.Holds(ctx); err != nil || len(holds) != 1 {
				t.Fatalf("delete must still wait for a new decision: %v, %v", holds, err)
			}
			ann.rng = rand.New(rand.NewPCG(247668, 100)) // approve the new preview
			report, _, err := finish(ctx, m, rec, clients)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "changed preview" {
				if report.Edits != 7 || report.Current != 1 || report.InHistory != 6 || len(report.Violations) != 0 {
					t.Fatalf("%s %v", report, report.Violations)
				}
			} else if len(report.Violations) != 1 || !strings.Contains(report.Violations[0], "stale") {
				t.Fatalf("checker missed %s: %v", scenario, report.Violations)
			}
		})
	}
}
