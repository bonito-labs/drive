package main

import (
	"errors"
	"testing"
	"time"
)

func TestHandoffs(t *testing.T) {
	o := options{Agents: 3, Rounds: 2, Bytes: 1024}
	r, err := measure(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if r.options != o || r.Reads != 6 || r.Elapsed <= 0 || r.Rate != 12/r.Elapsed {
		t.Fatalf("incorrect handoff accounting: %+v", r)
	}
}

func TestInvalidWorkloads(t *testing.T) {
	for _, o := range []options{{0, 1, 16}, {1025, 1, 16}, {1, 0, 16}, {1000, 1001, 16}, {1, 1, 15}, {1, 1, 65537}} {
		if _, err := measure(t.Context(), o); err == nil {
			t.Fatalf("accepted %+v", o)
		}
	}
}

func TestParallelFailure(t *testing.T) {
	failure := errors.New("wrong revision")
	seen := make([]bool, 4)
	err := parallel(make([]time.Duration, len(seen)), func(i int) error {
		seen[i] = true
		if i == 1 {
			return failure
		}
		return nil
	})
	if !errors.Is(err, failure) {
		t.Fatalf("got %v, want peer failure", err)
	}
	for i, finished := range seen {
		if !finished {
			t.Fatalf("worker %d did not finish", i)
		}
	}
}

func TestNearestRank(t *testing.T) {
	values := make([]time.Duration, 100)
	for i := range values {
		values[i] = time.Duration(100-i) * time.Millisecond
	}
	if got := percentiles(values); got != (latency{50, 95, 99}) {
		t.Fatalf("unexpected percentiles: %+v", got)
	}
}
