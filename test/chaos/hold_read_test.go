package chaos

import (
	"context"
	"math/rand/v2"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// A fault can interrupt the read that checks a stale approval. The decision
// itself has already returned and must not be sent again.
type faultAfterReview struct {
	api.Drive
	fault        error
	after        api.HeldDetail
	reads, tries int
}

func (d *faultAfterReview) Holds(context.Context) ([]api.Hold, error) {
	return []api.Hold{{ID: "first"}}, nil
}

func (d *faultAfterReview) Held(context.Context, string) (api.HeldDetail, error) {
	d.reads++
	if d.reads == 1 {
		return api.HeldDetail{Hold: api.Hold{ID: "first"}, Mark: "shown"}, nil
	}
	return d.after, d.fault
}

func (d *faultAfterReview) SettleHold(_ context.Context, _ string, yes bool, mark string) (api.HoldResult, error) {
	d.tries++
	if !yes || mark != "shown" {
		return api.HoldResult{}, api.Errorf(api.CodeInvalid, "unexpected decision")
	}
	return api.HoldResult{}, api.SettledMark(mark, "changed")
}

func TestInterruptedReviewCheck(t *testing.T) {
	for _, tc := range []struct {
		name, id, mark string
		fault          error
		ok             bool
	}{
		{"full disk", "first", "changed", api.Errorf(api.CodeFull, "full"), true},
		{"server restart", "first", "changed", errLost, true},
		{"unchanged after recovery", "first", "shown", errLost, false},
		{"unrelated hold", "second", "changed", errLost, false},
		{"missing mark", "first", "", errLost, false},
		{"never recovered", "first", "changed", errLost, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			target := newMemory("")
			rec, machines, err := start(target, Plan{Seed: 1798253319, Clients: 2})
			if err != nil {
				t.Fatal(err)
			}
			person := machines[0]
			wire := person.d.(*network)
			drive := &faultAfterReview{Drive: wire.Drive, fault: tc.fault}
			wire.Drive = drive
			person.rng = rand.New(rand.NewPCG(247668, 100)) // first decision is yes
			person.decide(ctx)
			person.restart()
			person.decide(ctx) // still interrupted, no second decision
			if drive.tries != 1 {
				t.Fatalf("sent %d decisions before verification", drive.tries)
			}
			if tc.name != "never recovered" {
				drive.after = api.HeldDetail{Hold: api.Hold{ID: tc.id}, Mark: tc.mark}
				drive.fault = nil
			}
			report, _, err := finish(ctx, target, rec, machines)
			if err != nil {
				t.Fatal(err)
			}
			if drive.tries != 1 || drive.reads != 4 || (len(report.Violations) == 0) != tc.ok {
				t.Fatalf("%d decisions, %d reads, violations: %v", drive.tries, drive.reads, report.Violations)
			}
		})
	}
}
