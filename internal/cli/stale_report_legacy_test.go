package cli

import (
	"context"
	"fmt"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

// Older services ignore the for_stale query parameter.
type oldStaleService struct{ api.Drive }

func (d oldStaleService) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	opt.ForStale = false
	return d.Drive.History(ctx, opt)
}

func staleAllReport(t *testing.T, r *rig, target string) staleReport {
	t.Helper()
	code, out, note := r.cli("", "stale", "--all", "--report", target)
	if code != 0 || note != "" {
		t.Fatalf("%s: code %d, stderr %s", target, code, note)
	}
	return parseStaleReport(t, out)
}

func TestStaleReportOlderService(t *testing.T) {
	r := newRig(t)
	device := r.mem.Open(apitest.Grant{Actor: api.Actor{User: "writer", Kind: api.DeviceToken}})
	changed := r.write("data/changed", "before")
	stable := r.write("data/stable", "original")
	put := func(path, session string, source api.Entry, base int64) api.Entry {
		t.Helper()
		res, err := device.Commit(t.Context(), api.CommitRequest{
			Key: api.NewKey(), Session: session, Reads: []api.Read{{ID: source.ID, Rev: source.Rev}},
			Ops: []api.Op{{Kind: api.OpPut, Path: path, Base: base, Exec: base != 0, Content: &api.Content{Size: 1, Inline: []byte("A")}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return res.Results[0].Entry
	}

	// A clean sibling must not turn an unexamined, stale output into a clean tree.
	a := put("work/sdk/report", "", changed, 0)
	// The scan of this subtree should need one shared page, even with
	// many sessionless device saves.
	var ops []api.Op
	for i := range 50 {
		ops = append(ops, api.Op{Kind: api.OpPut, Path: fmt.Sprintf("work/sdk/notes/%d", i), Content: &api.Content{}})
	}
	if _, err := device.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: ops}); err != nil {
		t.Fatal(err)
	}
	b := put("work/session/clean", "task", stable, 0)
	c := put("mode/report", "task", stable, 0)
	put(c.Path, "chmod", changed, c.Rev)
	r.write("data/changed", "after")
	for _, tc := range []struct {
		path   string
		status staleStatus
	}{
		{"work", staleStatusStale}, {a.Path, staleStatusStale}, {b.Path, staleStatusClean}, {"mode", staleStatusClean},
	} {
		if rep := staleAllReport(t, r, tc.path); rep.Status != tc.status || !rep.Complete {
			t.Fatalf("current %s: %+v", tc.path, rep)
		}
	}
	counted := &staleCallCounter{Drive: oldStaleService{Drive: r.drive}}
	r.drive = counted
	for _, tc := range []struct {
		path    string
		status  staleStatus
		missing bool
	}{
		{a.Path, staleStatusStale, false},
		{b.Path, staleStatusClean, false},
		{"work/session", staleStatusClean, false},
		{"work/sdk", staleStatusPartial, true},
		{"work", staleStatusPartial, true},
		{"mode", staleStatusPartial, true},
		{c.Path, staleStatusClean, false},
	} {
		counted.calls.Store(0)
		rep := staleAllReport(t, r, tc.path)
		if tc.path == "work/sdk" && counted.calls.Load() != 3 { // stat, list, shared history
			t.Errorf("older service: got %d calls for skipped device writes", counted.calls.Load())
		}
		if rep.Status != tc.status || rep.MissingHints != tc.missing ||
			tc.missing && (rep.Complete || len(rep.Warnings) != 1) || !tc.missing && !rep.Complete {
			t.Errorf("older %s: status=%q complete=%t checked=%t outputs=%d warnings=%q", tc.path, rep.Status, rep.Complete, rep.Checked, len(rep.Outputs), rep.Warnings)
		}
	}

	// Reliable results from the same folder still belong in outputs.
	put("work/session/changed", "task", changed, 0)
	if rep := staleAllReport(t, r, "work"); rep.Status != staleStatusStale || rep.Complete || !rep.MissingHints ||
		len(rep.Outputs) != 1 || rep.Outputs[0].Entry.Path != "work/session/changed" {
		t.Fatalf("mixed old server: %+v", rep)
	}
	// Legacy listings retain their best-effort behavior.
	r.expect(0, "", "No recorded inputs", "stale", "--json", "work/sdk")
	r.expect(0, "", "No recorded inputs", "history", "--stale", "--json", "work/sdk")
	// An older server can still resolve a rename through its ID fallback.
	r.expect(0, "work/sdk -> archived\n", "", "mv", "work/sdk", "archived")
	if rep := staleAllReport(t, r, "archived"); rep.Status != staleStatusStale || !rep.Complete || rep.MissingHints ||
		len(rep.Outputs) != 1 || rep.Outputs[0].Entry.Path != "archived/report" {
		t.Fatalf("renamed on old server: %+v", rep)
	}
}

type missingWriterHistory struct{ api.Drive }

func (d missingWriterHistory) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	if opt.ID != "" {
		return api.ChangePage{}, api.Errorf(api.CodeNotFound, "History unavailable.")
	}
	return d.Drive.History(ctx, opt)
}

type missingWriterCommit struct {
	api.Drive
	err error
}

func (d missingWriterCommit) CommitAt(context.Context, int64) (api.Commit, error) {
	return api.Commit{}, d.err
}

func TestStaleReportLookupErrors(t *testing.T) {
	r := newRig(t)
	r.write("notes/out", "check")
	d := r.drive
	for _, tc := range []struct {
		code api.Code
		exit int
	}{
		{api.CodeNotFound, ExitNotFound},
		{api.CodeForbidden, ExitDenied},
		{api.CodeInternal, ExitFailed},
		{api.CodeStale, ExitConflict},
	} {
		r.drive = missingWriterCommit{Drive: d, err: api.Errorf(tc.code, "Writer unavailable.")}
		for _, target := range []string{"notes/out", "notes", "/"} {
			r.expect(tc.exit, "", "Writer unavailable", "stale", "--report", target)
		}
		if tc.code == api.CodeNotFound {
			r.expect(0, "", "No recorded inputs", "stale", "--json", "notes")
		}
	}
	// A move forces the per-file lookup in a folder scan.
	r.drive = missingWriterHistory{Drive: d}
	r.expect(0, "notes/out -> notes/new\n", "", "mv", "notes/out", "notes/new")
	r.expect(ExitNotFound, "", "History unavailable", "stale", "--report", "notes")
	r.expect(0, "", "No recorded inputs", "stale", "--json", "notes")
}

// The first servers with writer hints did not flag a put in the same
// commit as a restore. A folder move can hide the restore from the page.
type earlyWriterHints struct{ api.Drive }

func (d earlyWriterHints) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	page, err := d.Drive.History(ctx, opt)
	page.RestoreHints = false
	for i := range page.Changes {
		page.Changes[i].Restored = false
	}
	return page, err
}

func TestStaleReportWithoutRestoreHint(t *testing.T) {
	r := newRig(t)
	source := r.write("data/source", "before")
	stable := r.write("data/stable", "same")
	write := func(path string, input api.Entry) api.Entry {
		t.Helper()
		res, err := r.drive.Commit(t.Context(), api.CommitRequest{
			Key: api.NewKey(), Session: "maker", Reads: []api.Read{{ID: input.ID, Rev: input.Rev}},
			Ops: []api.Op{{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 1, Inline: []byte("A")}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return res.Results[0].Entry
	}
	first := write("stage/sub/out", source)
	parent, err := r.drive.Stat(t.Context(), "stage")
	if err != nil {
		t.Fatal(err)
	}
	later := r.write(first.Path, "B")
	r.write(source.Path, "after")
	if _, err := r.drive.Commit(t.Context(), api.CommitRequest{
		Key: api.NewKey(), Session: "restore",
		Ops: []api.Op{
			{Kind: api.OpRestore, ID: first.ID, Base: later.Rev, RestoreRev: first.Rev},
			{Kind: api.OpMove, ID: parent.ID, Base: parent.Rev, To: "reports"},
			{Kind: api.OpPut, ID: first.ID, Base: later.Rev, Exec: true, Content: &api.Content{Size: 1, Inline: []byte("A")}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	write("reports/sub/clean", stable)
	if got := staleAllReport(t, r, "reports/sub"); got.Status != staleStatusStale || !got.Complete {
		t.Fatalf("current service: %+v", got)
	}
	counted := &staleCallCounter{Drive: earlyWriterHints{Drive: r.drive}}
	r.drive = counted
	if got := staleAllReport(t, r, "reports/sub/out"); got.Status != staleStatusStale || !got.Complete {
		t.Fatalf("file: %+v", got)
	}
	counted.calls.Store(0)
	r.expect(0, "", "", "stale", "--json", "--all", "reports/sub")
	legacyCalls := counted.calls.Swap(0)
	got := staleAllReport(t, r, "reports/sub")
	if got.Status != staleStatusPartial || !got.MissingHints || !got.Checked || got.Complete {
		t.Fatalf("folder: %+v", got)
	}
	if n := counted.calls.Load(); n > legacyCalls {
		t.Fatalf("report made %d calls, legacy made %d", n, legacyCalls)
	}
}
