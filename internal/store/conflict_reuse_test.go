package store

import (
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/names"
)

func TestConflictReusesOnlyItsOwnCopy(t *testing.T) {
	at := time.Now().UTC()
	now := func() time.Time { return at }
	s, _, drive := owned(t, t.TempDir(), now)
	defer s.Close()
	mem := apitest.NewMem("Work")
	mem.SetClock(now)
	check := func(t *testing.T, d api.Drive) {
		original := putFile(t, d, "plan.md", "shared", 0)
		who := original.Actor.Label
		if who == "" {
			who = original.Actor.Name
		}
		// A file imported by name has no link to the original.
		path := names.Conflict(original.Name, who, at.Format(time.DateOnly), 1)
		imported := putFile(t, d, path, "local", 0)
		save := func() api.CommitResult {
			r, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
				{Kind: api.OpPut, Path: original.Path, Content: text("local"), OnConflict: api.Copy},
			}})
			must(t, err)
			if len(r.Results) != 1 || r.Results[0].Outcome != api.Copied || r.Results[0].Copy == nil {
				t.Fatalf("expected one conflict copy, got %+v", r)
			}
			return r
		}
		first := save()
		copyEntry := first.Results[0].Copy
		if copyEntry.ID == imported.ID || copyEntry.CopyOf != original.ID || copyEntry.Path == path {
			t.Fatalf("reused an unrelated file: %+v", copyEntry)
		}
		again := save()
		if again.Seq != first.Seq || *again.Results[0].Copy != *copyEntry {
			t.Fatalf("expected reuse of %+v at seq %d, got %+v at seq %d", copyEntry, first.Seq, again.Results[0].Copy, again.Seq)
		}
	}
	t.Run("store", func(t *testing.T) { check(t, drive) })
	t.Run("memory", func(t *testing.T) {
		check(t, mem.Open(apitest.Grant{Actor: api.Actor{User: "ada", Name: "Ada"}, Owner: true}))
	})
}

func TestConflictCopiesOfFilesWithOneShortName(t *testing.T) {
	t.Parallel()
	_, d := person(t, fresh(t))
	// The conflict suffix pushes both distinguishing digits past the name limit.
	prefix := strings.Repeat("report-", 35)
	originals := []api.Entry{
		putFile(t, d, prefix+"1.md", "first", 0),
		putFile(t, d, prefix+"2.md", "second", 0),
	}
	req := api.CommitRequest{Key: api.NewKey()}
	for _, original := range originals {
		req.Ops = append(req.Ops, api.Op{Kind: api.OpPut, Path: original.Path, Content: text("template"), OnConflict: api.Copy})
	}
	result, err := d.Commit(bg, req)
	must(t, err)
	if len(result.Results) != len(originals) {
		t.Fatalf("got %d results for %d files", len(result.Results), len(originals))
	}
	for i, original := range originals {
		got := result.Results[i]
		if got.Outcome != api.Copied || got.Entry.ID != original.ID || got.Copy == nil {
			t.Fatalf("result %d: %+v", i, got)
		}
		saved, err := d.Stat(bg, got.Copy.Path)
		must(t, err)
		if got.Copy.CopyOf != original.ID || saved.CopyOf != original.ID || saved.ID != got.Copy.ID || saved.Rev != got.Copy.Rev {
			t.Fatalf("original %s, reported %+v, saved %+v", original.ID, got.Copy, saved)
		}
		reads(t, d, saved.ID, saved.Rev, []byte("template"))
	}
}
