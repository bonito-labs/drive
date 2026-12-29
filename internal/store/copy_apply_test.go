package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Windows refuses to remove apply.log while its writer is open.
func TestReplicaApplyLog(t *testing.T) {
	t.Parallel()
	l := lead(t)
	dir := t.TempDir()
	r := replica(t, dir, ReplicaOptions{})
	checkLog := func(want bool) {
		t.Helper()
		if found, err := there(r.path(applyFile)); err != nil || found != want {
			t.Fatalf("apply.log present = %t, want %t: %v", found, want, err)
		}
	}

	// Stop after one acknowledged round, before another heartbeat.
	k := connect(t, l.s, r, nil, CopyOptions{Gap: time.Millisecond, Heartbeat: time.Hour})
	k.rounds(1)
	sent, received := k.stop()
	if !errors.Is(sent, context.Canceled) || !errors.Is(received, context.Canceled) {
		t.Fatal(sent, received)
	}
	checkLog(false)
	l.identical(r)

	stopAt := func(step string) error {
		t.Helper()
		stop := errors.New(step)
		r.step = func(name string) error {
			if name == step {
				return stop
			}
			return nil
		}
		k := connect(t, l.s, r, nil, quick)
		defer k.cancel()
		sent, received := k.wait()
		if !errors.Is(received, stop) {
			t.Fatal(step, sent, received)
		}
		return sent
	}

	// A write failure leaves the old copy intact and no log.
	was := r.State()
	l.write()
	if err := stopAt("log-written"); !errors.As(err, new(*CopyRefused)) || r.State().Count != was.Count {
		t.Fatal(err, r.State())
	}
	checkLog(false)

	// Once applying has begun, the sealed log must survive for replay.
	stopAt("grown")
	checkLog(true)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	r = replica(t, dir, ReplicaOptions{})
	if err := r.replay(); err != nil {
		t.Fatal(err)
	}
	checkLog(false)
	l.identical(r)
}
