//go:build unix

package chaos

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/test/harness"
)

// TestMountsKeepEveryLine saves files through several mounts while these are
// killed and cut off.
func TestMountsKeepEveryLine(t *testing.T) {
	if testing.Short() {
		t.Skip("mounts real folders")
	}
	t.Cleanup(harness.Cleanup)
	length, deadline := 20*time.Second, time.Now()
	if *total > 0 {
		length, deadline = *round, deadline.Add(*total)
	}
	for i := uint64(0); i == 0 || time.Now().Before(deadline) && !t.Failed(); i++ {
		ctx, cancel := context.WithTimeout(t.Context(), length+6*time.Minute)
		report, logs, err := Mounts(ctx, 3, Plan{Seed: *seed + i, Duration: length})
		cancel()
		if report != nil {
			t.Logf("seed %d: %s Failed saves: %v", *seed+i, report, report.Errors)
		}
		if err != nil {
			t.Errorf("seed %d: %v", *seed+i, err)
		}
		if report != nil && len(report.Violations) > 0 {
			t.Errorf("seed %d:\n%s", *seed+i, strings.Join(report.Violations, "\n"))
		}
		if t.Failed() {
			t.Logf("logs and history are in %s", saveLogs("mounts", logs))
		}
	}
}

// The accounting has to tell apart a line that never arrived, one that somebody
// replaced without seeing it, and one that was taken out on purpose.
func TestFolderAccounting(t *testing.T) {
	d := apitest.NewMem("lines").Open(apitest.Grant{Actor: api.Actor{User: "u", Name: "U", Label: "p1"}})
	put := func(key, p, body string, base int64) api.Entry {
		t.Helper()
		done, err := d.Commit(t.Context(), api.CommitRequest{Key: key, Ops: []api.Op{{
			Kind: api.OpPut, Path: p, Base: base, Content: &api.Content{Size: int64(len(body)), Inline: []byte(body)},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		return done.Results[0].Entry
	}
	first := put("1", "a.md", "kept\nunseen\nchosen\n", 0)
	put("2", "a.md", "kept\nlater\n", first.Rev)
	gone := put("3", "b.md", "deleted\n", 0)
	if _, err := d.Commit(t.Context(), api.CommitRequest{Key: "4", Ops: []api.Op{{Kind: api.OpDelete, ID: gone.ID, Base: gone.Rev}}}); err != nil {
		t.Fatal(err)
	}
	put("5", "a (conflict p0 2026-12-25).md", "copied\n", 0)

	now := time.Now()
	line := func(synced bool) savedLine {
		return savedLine{who: "p0", file: "a.md", how: "save", synced: synced, at: now}
	}
	l := &ledger{removed: map[string]bool{"chosen": true}, saved: map[string]savedLine{
		"kept": line(true), "later": line(true), "chosen": line(true), "deleted": line(true), "copied": line(true),
		"unseen": line(true), "never": line(true), "unsynced": line(false),
	}}
	r := &FolderReport{}
	if err := account(t.Context(), d, l, []*desk{{id: 0, kills: []time.Time{now.Add(time.Second)}}}, r); err != nil {
		t.Fatal(err)
	}
	if r.Current != 2 || r.Copies != 1 || r.Removed != 2 || r.AtRisk != 1 || len(r.Violations) != 2 {
		t.Fatalf("%s\n%s", r, strings.Join(r.Violations, "\n"))
	}
	if !strings.HasPrefix(r.Violations[0], `LOST: "never"`) || !strings.HasPrefix(r.Violations[1], `OVERWROTE: "unseen"`) {
		t.Fatal(strings.Join(r.Violations, "\n"))
	}
}
