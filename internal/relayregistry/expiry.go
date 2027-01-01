package relayregistry

import (
	"context"
	"errors"
	"time"
)

// MarkActive persists the first authenticated host registration before READY.
// The token identifies this assignment even after a port has been recycled.
// Pass the relay's own context so concurrent removal can cancel this wait.
func MarkActive(ctx context.Context, dir, token string) error {
	if err := mu.Acquire(ctx, 1); err != nil {
		return err
	}
	defer mu.Release(1)
	records, err := read(dir)
	if err != nil {
		return err
	}
	for i, r := range records {
		if r.Token != token {
			continue
		}
		if r.SignedUpAt.IsZero() || !r.FirstActiveAt.IsZero() {
			return nil
		}
		records[i].FirstActiveAt = time.Now().UTC()
		return save(dir, records)
	}
	return errors.New("relay assignment no longer exists")
}

// Reap reclaims only self-service signups whose host never registered.
// For offline cleanup pass nil callbacks. Live callbacks must not call back
// into the registry. A failed disconnect keeps that assignment for a retry.
func Reap(dir string, now time.Time, ttl time.Duration, listeningSince func(string) time.Time, deactivate func(string) error) (int, error) {
	if ttl <= 0 {
		return 0, errors.New("signup lifetime must be positive")
	}
	mu.Acquire(context.Background(), 1)
	defer mu.Release(1)
	records, err := read(dir)
	if err != nil {
		return 0, err
	}

	kept := make([]record, 0, len(records))
	var expired []record
	for _, r := range records {
		due := !r.SignedUpAt.IsZero() && r.FirstActiveAt.IsZero() && !r.SignedUpAt.Add(ttl).After(now)
		if due && listeningSince != nil {
			// A host may already be retrying after an outage or a port
			// conflict. Allow a full retry cycle on the recovered listener.
			since := listeningSince(r.tenant().Public)
			due = !since.IsZero() && now.Sub(since) >= min(ttl, 30*time.Second)
		}
		if due {
			expired = append(expired, r)
		} else {
			kept = append(kept, r)
		}
	}
	count := len(expired)
	if count == 0 {
		return 0, nil
	}
	// Persist first. Never disconnect a listener if the disk still records
	// it as reserved. The mutex prevents reuse until all callbacks finish.
	if err := save(dir, kept); err != nil {
		return 0, err
	}
	if deactivate == nil {
		return count, nil
	}
	var failures []error
	for _, r := range expired {
		if err := deactivate(r.tenant().Public); err != nil {
			failures = append(failures, err)
			kept = append(kept, r)
			count--
		}
	}
	if len(failures) > 0 {
		failures = append(failures, save(dir, kept))
	}
	return count, errors.Join(failures...)
}
