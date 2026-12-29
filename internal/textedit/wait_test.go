package textedit

import (
	"context"
	"testing"
	"time"
)

func TestWaitEnds(t *testing.T) {
	start := time.Now()
	tries := 0
	for Wait(t.Context(), start, tries, 300*time.Millisecond) {
		tries++
	}
	if took := time.Since(start); tries < 3 || took > 2*time.Second {
		t.Fatalf("%d tries in %s", tries, took)
	}
	done, cancel := context.WithCancel(t.Context())
	cancel()
	if Wait(done, time.Now(), 0, time.Minute) {
		t.Fatal("waited although the call was over")
	}
}

func TestWhoWaitedLongTriesOften(t *testing.T) {
	const patience = time.Minute
	began, start := time.Now(), time.Now().Add(-patience/2)
	for try := range 20 {
		if !Wait(t.Context(), start, try, patience) {
			t.Fatal("gave up with half of its patience left")
		}
	}
	if took := time.Since(began); took > time.Second {
		t.Errorf("20 pauses took %s", took)
	}
}
