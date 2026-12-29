package store

import (
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/names"
)

func TestConflictCopyKeepsTheExecutableBit(t *testing.T) {
	at := time.Now().UTC()
	now := func() time.Time { return at }
	s, _, drive := owned(t, t.TempDir(), now)
	defer s.Close()
	mem := apitest.NewMem("Work")
	mem.SetClock(now)
	check := func(t *testing.T, d api.Drive) {
		const script = "#!/bin/sh\necho ready\n"
		base := putFile(t, d, "build.sh", "old", 0)
		op := api.Op{Kind: api.OpPut, Path: base.Path, Content: text(script), OnConflict: api.Copy}
		first, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
		must(t, err)
		if len(first.Results) != 1 || first.Results[0].Outcome != api.Copied || first.Results[0].Copy == nil {
			t.Fatalf("expected an initial conflict copy: %+v", first)
		}
		previous := first.Results[0].Copy
		head := putFile(t, d, base.Path, script, base.Rev)
		if previous.Exec || head.Exec || previous.CopyOf != head.ID || previous.CID != head.CID {
			t.Fatalf("unexpected initial copy %+v and original %+v", previous, head)
		}

		// Another upload of the same script now differs only in its executable bit.
		op.Exec = true
		got, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
			op, fzPut("notes.txt", "ready", 0),
		}})
		must(t, err)
		if len(got.Results) != 2 || got.Results[0].Outcome != api.Copied || got.Results[1].Outcome != api.Applied {
			t.Fatalf("unexpected batch results: %+v", got)
		}
		copyEntry := got.Results[0].Copy
		if copyEntry == nil || !copyEntry.Exec || copyEntry.CopyOf != head.ID || copyEntry.ID == previous.ID ||
			copyEntry.CID != head.CID || copyEntry.Rev != got.Seq {
			t.Fatalf("expected a separate executable copy, got %+v", copyEntry)
		}
		for _, want := range []api.Entry{head, *previous, *copyEntry} {
			saved, err := d.StatID(bg, want.ID)
			must(t, err)
			if saved.Exec != want.Exec || saved.Rev != want.Rev || saved.CID != want.CID {
				t.Fatalf("saved %+v, want %+v", saved, want)
			}
		}

		// A fresh upload with the same mode and bytes reuses that copy.
		later := at.Add(time.Hour)
		op.ModTime = &later
		again, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
		must(t, err)
		if again.Seq != got.Seq || len(again.Results) != 1 || again.Results[0].Outcome != api.Copied ||
			again.Results[0].Copy == nil || *again.Results[0].Copy != *copyEntry {
			t.Fatalf("expected reuse of %+v at seq %d, got %+v", copyEntry, got.Seq, again)
		}
	}
	t.Run("store", func(t *testing.T) { check(t, drive) })
	t.Run("memory", func(t *testing.T) {
		check(t, mem.Open(apitest.Grant{Actor: api.Actor{User: "ada", Name: "Ada"}, Owner: true}))
	})
}

func TestShortenedConflictCopyKeepsTheExecutableBit(t *testing.T) {
	clock := newClock()
	s, _, d := owned(t, t.TempDir(), clock.now)
	defer s.Close()

	// Leave 46 bytes for the script. Both conflict names need shorter stems.
	const name = "prepare-release-artifacts.sh"
	prefix := strings.Repeat("release-artifacts/", 225)
	head := putFile(t, d, prefix+name, "original", 0)
	who := head.Actor.Label
	if who == "" {
		who = head.Actor.Name
	}
	cut := func(n int) string {
		t.Helper()
		p, ok := names.ConflictIn(strings.TrimSuffix(prefix, "/"), name, who, clock.now().Format(time.DateOnly), n)
		if !ok {
			t.Fatalf("expected a shortened conflict path for copy %d", n)
		}
		return p
	}
	first, second := cut(1), cut(2)
	op := api.Op{Kind: api.OpPut, Path: head.Path, Content: text("updated"), OnConflict: api.Copy}
	seed, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op}})
	must(t, err)
	old, err := d.Stat(bg, first)
	must(t, err)
	if old.Exec || old.CopyOf != head.ID || old.Rev != seed.Seq {
		t.Fatalf("unexpected first copy %q at revision %d", old.Name, old.Rev)
	}

	executable := op
	executable.Exec = true
	got, err := d.Commit(bg, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{op, executable}})
	must(t, err)
	if len(got.Results) != 2 {
		t.Fatalf("got %d results, want two", len(got.Results))
	}
	for i, path := range []string{first, second} {
		r := got.Results[i]
		if r.Outcome != api.Copied || r.Copy == nil || r.Copy.Path != path || r.Copy.Exec != (i == 1) {
			t.Fatalf("op %d did not return the expected shortened copy with exec=%t", i, i == 1)
		}
		e, err := d.Stat(bg, path)
		must(t, err)
		if e.ID != r.Copy.ID || e.Exec != r.Copy.Exec || e.CopyOf != head.ID || e.CID != old.CID {
			t.Fatalf("wrong saved copy for op %d: %q exec=%t", i, e.Name, e.Exec)
		}
		if i == 0 && (e.ID != old.ID || e.Rev != old.Rev) || i == 1 && (e.ID == old.ID || e.Rev != got.Seq) {
			t.Fatalf("wrong copy identity or revision for op %d: %q at %d", i, e.ID, e.Rev)
		}
	}
}
