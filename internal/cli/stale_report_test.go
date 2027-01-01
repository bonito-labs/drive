package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func parseStaleReport(t *testing.T, out string) staleReport {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 1 || lines[0] == "" {
		t.Fatalf("expected one JSON line, got %q", out)
	}
	var rep staleReport
	if err := json.Unmarshal([]byte(lines[0]), &rep); err != nil {
		t.Fatalf("unmarshal stale report %q: %v", out, err)
	}
	if rep.Outputs == nil || rep.Unresolved == nil {
		t.Fatal("outputs and unresolved must be JSON arrays")
	}
	if rep.Stale != (len(rep.Outputs) > 0) || rep.Complete != (!rep.More && !rep.AtLimit && !rep.MissingHints && len(rep.Unresolved) == 0) {
		t.Fatalf("inconsistent report: %s", out)
	}
	return rep
}

func TestStaleCheckOrder(t *testing.T) {
	d := newDesk(t)
	const source, review = "orders/quantity.txt", "orders/review.md"
	d.at("team", "notes.txt", "Draft.\n")
	d.at("team", source, "400\n")
	d.vars["BONITO_SESSION"] = "review"
	d.reads("team", source, "400\n")
	d.at("team", review, "Print 400 copies.\n")
	d.ok("stale", "--check", review)

	d.at("team", "notes.txt", "Unrelated edit.\n")
	d.ok("stale", "--check", review)

	// The usual filter hides a correction by the same session.
	d.at("team", source, "1400\n")
	if rep := parseStaleReport(t, d.ok("stale", "--report", review).out); rep.Status != staleStatusHiddenOnly {
		t.Fatalf("expected a filtered change: %+v", rep)
	}
	d.exits(ExitFailed, "changed", "stale", "--check", review)
	want := d.ok("stale", "--report", "--all", review).out
	for _, flag := range []string{"--report", "--json"} {
		got := d.run("stale", "--check", flag, review)
		if got.status != ExitFailed || got.out != want || got.errOut != "" {
			t.Fatalf("--check %s: %+v, want exit 1 with %s", flag, got, want)
		}
	}

	d.vars["BONITO_SESSION"] = "updated-review"
	d.reads("team", source, "1400\n")
	d.at("team", review, "Print 1,400 copies.\n")
	if got := d.ok("stale", "--check", review); got.out != "" || got.errOut != "" {
		t.Fatalf("expected a quiet check: %+v", got)
	}

	delete(d.vars, "BONITO_SESSION")
	d.ok("rm", source)
	d.exits(ExitFailed, "changed", "stale", "--check", review)
}

func TestStaleCheckRequiresOneFile(t *testing.T) {
	r := newRig(t)
	r.write("orders/plain.md", "No recorded reads.")
	r.expect(ExitFailed, "", "no recorded inputs", "stale", "--check", "orders/plain.md")
	r.expect(ExitUsage, "", "one file", "stale", "--check")
	r.expect(ExitUsage, "", "give one path", "stale", "--check", "a", "b")
	r.expect(ExitUsage, "", "folder", "stale", "--check", "orders")
	r.expect(ExitUsage, "", "folder", "stale", "--check", "/")
	r.expect(ExitUsage, "", "--text", "stale", "--check", "--text", "orders/plain.md")
	r.expect(ExitNotFound, "", "missing", "stale", "--check", "missing")
	r.drive = missingWriterCommit{Drive: r.drive, err: api.Errorf(api.CodeForbidden, "Writer unavailable.")}
	r.expect(ExitDenied, "", "Writer unavailable", "stale", "--check", "orders/plain.md")
}

func TestStaleReportStatesOnTempDrive(t *testing.T) {
	d := newDesk(t)

	// Empty drive root has no sources.
	rootEmpty := d.ok("stale", "--report")
	if rootEmpty.errOut != "" {
		t.Fatalf("unexpected stderr: %q", rootEmpty.errOut)
	}
	rep := parseStaleReport(t, rootEmpty.out)
	if rep.Target != "/" || rep.Kind != api.Folder || rep.Status != staleStatusNoSources || rep.Stale || !rep.Complete || rep.Checked || len(rep.Outputs) != 0 || len(rep.Unresolved) != 0 || len(rep.Warnings) != 1 {
		t.Fatalf("empty root report: %+v", rep)
	}

	// Ordinary file with no recorded sources, plus self-read only file.
	d.at("team", "notes/plain.md", "hand-written\n")
	plain := d.ok("stale", "--report", "notes/plain.md")
	if plain.errOut != "" {
		t.Fatalf("unexpected stderr: %q", plain.errOut)
	}
	rep = parseStaleReport(t, plain.out)
	if rep.Target != "notes/plain.md" || rep.Kind != api.File || rep.Status != staleStatusNoSources || rep.Stale || !rep.Complete || rep.Checked || len(rep.Outputs) != 0 || len(rep.Warnings) != 1 || !strings.Contains(rep.Warnings[0], "no recorded inputs") {
		t.Fatalf("plain file report: %+v", rep)
	}
	// Existing --json still leaves stdout empty and warns on stderr.
	legacy := d.ok("stale", "--json", "notes/plain.md")
	if legacy.out != "" || !strings.Contains(legacy.errOut, "no recorded inputs") {
		t.Fatalf("legacy --json plain: %+v", legacy)
	}

	d.vars["BONITO_SESSION"] = "self-only"
	d.reads("team", "notes/plain.md", "hand-written\n")
	d.at("team", "notes/plain.md", "hand-written v2\n")
	delete(d.vars, "BONITO_SESSION")
	rep = parseStaleReport(t, d.ok("stale", "--report", "notes/plain.md").out)
	if rep.Status != staleStatusNoSources || rep.Checked || !rep.Complete {
		t.Fatalf("self-read file report: %+v", rep)
	}

	// Clean check: recorded inputs exist and are unchanged.
	d.at("team", "data/sales.csv", "north,1\nsouth,2\n")
	d.at("team", "data/costs.csv", "rent,3\n")
	d.vars["BONITO_SESSION"] = "maker"
	d.reads("team", "data/sales.csv", "north,1\nsouth,2\n")
	d.reads("team", "data/costs.csv", "rent,3\n")
	d.at("team", "reports/q3.md", "3 in all\n")
	delete(d.vars, "BONITO_SESSION")

	for _, target := range []string{"reports/q3.md", "reports", "/"} {
		res := d.ok("stale", "--report", target)
		if res.errOut != "" {
			t.Fatalf("%s stderr: %q", target, res.errOut)
		}
		rep = parseStaleReport(t, res.out)
		if rep.Status != staleStatusClean || rep.Stale || !rep.Complete || !rep.Checked || rep.Hidden != 0 || rep.More || rep.AtLimit || len(rep.Outputs) != 0 || len(rep.Unresolved) != 0 || len(rep.Warnings) != 0 {
			t.Fatalf("clean %s: %+v", target, rep)
		}
	}

	// Hidden/filtered input (whitespace-only change by another session).
	d.vars["BONITO_SESSION"] = "other"
	d.at("team", "data/costs.csv", "rent,3\r\n")
	for _, args := range [][]string{{"stale", "--report", "reports/q3.md"}, {"stale", "--report", "--json", "reports"}} {
		res := d.ok(args...)
		if res.errOut != "" {
			t.Fatalf("%v stderr: %q", args, res.errOut)
		}
		rep = parseStaleReport(t, res.out)
		if rep.Status != staleStatusHiddenOnly || rep.Stale || !rep.Complete || !rep.Checked || rep.Hidden != 1 || len(rep.Outputs) != 0 || len(rep.Warnings) != 1 || !strings.Contains(rep.Warnings[0], "Left out 1 changed input") {
			t.Fatalf("hidden %v: %+v", args, rep)
		}
	}
	// Legacy --json still emits empty stdout + stderr warning.
	legacy = d.ok("stale", "--json", "reports/q3.md")
	if legacy.out != "" || !strings.Contains(legacy.errOut, "Left out 1 changed input") {
		t.Fatalf("legacy hidden: %+v", legacy)
	}
	// Opting into --all reveals the filtered change as stale.
	rep = parseStaleReport(t, d.ok("stale", "--report", "--all", "reports/q3.md").out)
	if rep.Status != staleStatusStale || !rep.Stale || !rep.All || !rep.Complete || rep.Hidden != 0 || len(rep.Outputs) != 1 || rep.Outputs[0].Entry.Path != "reports/q3.md" {
		t.Fatalf("hidden --all: %+v", rep)
	}

	// Real content change -> positive stale state (with 1 hidden input also reported).
	d.at("team", "data/sales.csv", "north,9\nsouth,2\n")
	for _, target := range []string{"reports/q3.md", "reports"} {
		res := d.ok("stale", "--report", target)
		if res.errOut != "" {
			t.Fatalf("%s stderr: %q", target, res.errOut)
		}
		rep = parseStaleReport(t, res.out)
		if rep.Status != staleStatusStale || !rep.Stale || !rep.Complete || !rep.Checked || rep.Hidden != 1 || len(rep.Outputs) != 1 || rep.Outputs[0].Entry.Path != "reports/q3.md" || len(rep.Outputs[0].Inputs) != 1 || rep.Outputs[0].Inputs[0].Path != "data/sales.csv" {
			t.Fatalf("stale %s: %+v", target, rep)
		}
	}

	// Deleted input -> positive stale state with state == "gone".
	d.vars["BONITO_SESSION"] = "maker2"
	d.at("team", "data/tmp.csv", "1\n")
	d.reads("team", "data/tmp.csv", "1\n")
	d.at("team", "reports/brief.md", "uses tmp.csv\n")
	delete(d.vars, "BONITO_SESSION")
	d.ok("rm", "data/tmp.csv")
	rep = parseStaleReport(t, d.ok("stale", "--report", "reports/brief.md").out)
	if rep.Status != staleStatusStale || !rep.Stale || len(rep.Outputs) != 1 || len(rep.Outputs[0].Inputs) != 1 || rep.Outputs[0].Inputs[0].State != "gone" {
		t.Fatalf("gone input: %+v", rep)
	}

	// Ambiguous restore on the real temporary drive (file and folder).
	d.at("team", "private/src.csv", "one\n")
	srcEntry, err := d.drive.Stat(t.Context(), "private/src.csv")
	if err != nil {
		t.Fatal(err)
	}
	res1, err := d.drive.Commit(t.Context(), api.CommitRequest{
		Key: api.NewKey(), Session: "bot", Reads: []api.Read{{ID: srcEntry.ID, Rev: srcEntry.Rev}},
		Ops: []api.Op{{Kind: api.OpPut, Path: "stage/out.md", Content: &api.Content{Size: 1, Inline: []byte("A")}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	first := res1.Results[0].Entry
	d.ok("mv", "stage/out.md", "ambig/out.md")
	// Push the original write past the first history page so matching bytes/modtime are ambiguous.
	for range 12 {
		d.ok("mv", "ambig/out.md", "stage/out.md")
		d.ok("mv", "stage/out.md", "ambig/out.md")
	}
	d.at("team", "ambig/out.md", "B")
	cur, err := d.drive.Stat(t.Context(), "ambig/out.md")
	if err != nil {
		t.Fatal(err)
	}
	when := first.ModTime
	if _, err := d.drive.Commit(t.Context(), api.CommitRequest{
		Key: api.NewKey(),
		Ops: []api.Op{{Kind: api.OpPut, ID: first.ID, Base: cur.Rev, ModTime: &when, Content: &api.Content{Size: 1, Inline: []byte("A")}}},
	}); err != nil {
		t.Fatal(err)
	}
	d.at("team", "ambig/out.md", "C")
	cur, err = d.drive.Stat(t.Context(), "ambig/out.md")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.drive.Commit(t.Context(), api.CommitRequest{
		Key: api.NewKey(),
		Ops: []api.Op{{Kind: api.OpRestore, ID: first.ID, Base: cur.Rev, RestoreRev: first.Rev}},
	}); err != nil {
		t.Fatal(err)
	}

	for _, target := range []string{"ambig/out.md", "ambig"} {
		res := d.ok("stale", "--report", target)
		if res.errOut != "" {
			t.Fatalf("%s stderr: %q", target, res.errOut)
		}
		rep = parseStaleReport(t, res.out)
		if rep.Status != staleStatusAmbiguousRestore || rep.Stale || rep.Complete || rep.Checked ||
			len(rep.Unresolved) != 1 || rep.Unresolved[0].Path != "ambig/out.md" || rep.Unresolved[0].Actor != (api.Actor{}) ||
			len(rep.Warnings) != 1 || !strings.Contains(rep.Warnings[0], "was restored at revision") {
			t.Fatalf("ambiguous restore %s: %+v", target, rep)
		}
	}
	legacy = d.ok("stale", "--json", "ambig/out.md")
	if legacy.out != "" || !strings.Contains(legacy.errOut, "was restored at revision") {
		t.Fatalf("legacy ambiguous restore: %+v", legacy)
	}
	d.exits(ExitFailed, "original writer and inputs are unknown", "stale", "--check", "ambig/out.md")

	// A confirmed change wins the status, while the unresolved restore
	// keeps the scan incomplete even after a parent folder rename.
	d.ok("mv", "ambig", "reports/archive")
	rep = parseStaleReport(t, d.ok("stale", "--report", "--all", "reports").out)
	if rep.Status != staleStatusStale || rep.Complete || !rep.Checked || len(rep.Outputs) != 2 ||
		len(rep.Unresolved) != 1 || rep.Unresolved[0].Path != "reports/archive/out.md" {
		t.Fatalf("mixed folder: %+v", rep)
	}
}

func TestStaleReportRenamedSession(t *testing.T) {
	d := newDesk(t)
	report := func(target string, flags ...string) staleReport {
		t.Helper()
		args := append([]string{"stale", "--report", target}, flags...)
		got := d.ok(args...)
		if got.errOut != "" {
			t.Fatalf("%s: %s", target, got.errOut)
		}
		return parseStaleReport(t, got.out)
	}
	d.ok("mkdir", "draft/empty/deep")
	for _, path := range []string{"draft", "draft/empty/deep"} {
		if r := report(path); r.Status != staleStatusNoSources || !r.Complete || r.Checked {
			t.Fatalf("empty %s: %+v", path, r)
		}
	}

	d.at("team", "data/a.csv", "one")
	original, err := d.drive.Stat(t.Context(), "data/a.csv")
	if err != nil {
		t.Fatal(err)
	}
	d.vars["BONITO_SESSION"] = "writer"
	d.reads("team", "data/a.csv", "one")
	d.at("team", "draft/sub/result", "one")
	d.ok("mv", "draft", "sent")
	d.ok("mv", "data/a.csv", "data/b.csv")
	if r := report("team:./sent/sub/"); r.Status != staleStatusClean || r.Target != "sent/sub" || !r.Checked || !r.Complete {
		t.Fatalf("rename alone: %+v", r)
	}
	d.at("team", "data/b.csv", "two")
	for _, path := range []string{"sent", "sent/sub", "sent/sub/result"} {
		r := report(path)
		if r.Status != staleStatusHiddenOnly || r.Hidden != 1 || !r.Complete || !r.Checked || r.Stale {
			t.Fatalf("same session %s: %+v", path, r)
		}
		r = report(path, "--all")
		if !r.All || r.Status != staleStatusStale || r.Hidden != 0 || !r.Complete || len(r.Outputs) != 1 ||
			r.Outputs[0].Entry.Path != "sent/sub/result" || len(r.Outputs[0].Inputs) != 1 {
			t.Fatalf("all changes %s: %+v", path, r)
		}
		// A manifest can return today's path even for a prior revision.
		// Match the original file and revision, then check its new path.
		in := r.Outputs[0].Inputs[0]
		if in.ID != original.ID || in.Rev != original.Rev || in.State != "changed" || in.Path != "data/b.csv" ||
			in.Was != "" && in.Was != original.Path || in.Now == nil || in.Now.ID != original.ID || in.Now.Rev <= original.Rev {
			t.Fatalf("renamed source %s: %+v", path, in)
		}
		legacy := d.ok("stale", "--all", "--json", path)
		encoded, err := json.Marshal(r.Outputs[0])
		if err != nil || string(encoded)+"\n" != legacy.out || legacy.errOut != "" {
			t.Fatalf("renamed output differs from --json: %v, %s", err, legacy.out)
		}
	}
	if r := report("sent/empty"); r.Status != staleStatusNoSources || r.Checked {
		t.Fatalf("empty sibling: %+v", r)
	}
	d.vars["BONITO_SESSION"] = "other"
	d.at("team", "data/b.csv", "three")
	if r := report("sent"); r.Status != staleStatusStale || r.Hidden != 0 {
		t.Fatalf("other session: %+v", r)
	}
}

func TestStaleReportPartialAndFlags(t *testing.T) {
	r := newRig(t)

	// Partial history via api.MaxReads (1000 recorded reads).
	var reads []api.Read
	for i := range api.MaxReads {
		e := r.write("data", fmt.Sprint(i))
		reads = append(reads, api.Read{ID: e.ID, Rev: e.Rev})
	}
	if _, err := r.drive.Commit(t.Context(), api.CommitRequest{
		Key: api.NewKey(), Session: "writer", Reads: reads,
		Ops: []api.Op{{Kind: api.OpPut, Path: "out/report.md", Content: &api.Content{Size: 1, Inline: []byte("x")}}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"out/report.md", "out"} {
		status, out, errOut := r.cli("", "stale", "--report", "--all", target)
		if status != 0 || errOut != "" {
			t.Fatalf("%s: status %d stderr %q", target, status, errOut)
		}
		rep := parseStaleReport(t, out)
		if rep.Status != staleStatusPartial || rep.Stale || rep.Complete || !rep.Checked || !rep.AtLimit || rep.More || len(rep.Outputs) != 0 || len(rep.Warnings) != 1 || !strings.Contains(rep.Warnings[0], "Earlier reads may be missing") {
			t.Fatalf("at_limit %s: %+v", target, rep)
		}
	}

	r.expect(ExitFailed, "", "Earlier reads may be missing", "stale", "--check", "out/report.md")

	// Usage and not-found errors.
	r.expect(ExitUsage, "", "not both", "stale", "--report", "--text", "out/report.md")
	r.expect(ExitNotFound, "", "nope", "stale", "--report", "nope")
	r.expect(ExitUsage, "", "give one path", "stale", "--report", "a", "b")

	// Help text includes --report and a copyable example.
	status, helpOut, errOut := r.cli("", "stale", "--help")
	if status != 0 || errOut != "" || !strings.Contains(helpOut, "--report") || !strings.Contains(helpOut, "bonito stale --report") {
		t.Fatalf("help: status %d err %q\n%s", status, errOut, helpOut)
	}
	if !strings.Contains(helpOut, "bonito stale --check reports/q3.md") || !strings.Contains(helpOut, "unrecorded reads") {
		t.Fatalf("missing check example or coverage limit:\n%s", helpOut)
	}
}

type staleCallCounter struct {
	api.Drive
	calls atomic.Int32
}

func (c *staleCallCounter) Stat(ctx context.Context, path string) (api.Entry, error) {
	c.calls.Add(1)
	return c.Drive.Stat(ctx, path)
}

func (c *staleCallCounter) StatID(ctx context.Context, id string) (api.Entry, error) {
	c.calls.Add(1)
	return c.Drive.StatID(ctx, id)
}

func (c *staleCallCounter) List(ctx context.Context, opt api.ListOptions) (api.EntryPage, error) {
	c.calls.Add(1)
	return c.Drive.List(ctx, opt)
}

func (c *staleCallCounter) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	c.calls.Add(1)
	return c.Drive.History(ctx, opt)
}

func (c *staleCallCounter) CommitAt(ctx context.Context, seq int64) (api.Commit, error) {
	c.calls.Add(1)
	return c.Drive.CommitAt(ctx, seq)
}

func (c *staleCallCounter) Manifest(ctx context.Context, id string, rev int64) (api.Manifest, error) {
	c.calls.Add(1)
	return c.Drive.Manifest(ctx, id, rev)
}

func (c *staleCallCounter) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	c.calls.Add(1)
	return c.Drive.ReadBlock(ctx, hash, offset, length)
}

func TestStaleReportNoExtraCallsAndMoreCoverage(t *testing.T) {
	r := newRig(t)
	in := r.write("data/in.csv", "1\n")
	if _, err := r.drive.Commit(t.Context(), api.CommitRequest{
		Key: api.NewKey(), Session: "s", Reads: []api.Read{{ID: in.ID, Rev: in.Rev}},
		Ops: []api.Op{{Kind: api.OpPut, Path: "reports/r.md", Content: &api.Content{Size: 1, Inline: []byte("r")}}},
	}); err != nil {
		t.Fatal(err)
	}
	r.write("data/in.csv", "2\n")

	counted := &staleCallCounter{Drive: r.drive}
	r.drive = counted
	for _, target := range []string{"reports/r.md", "reports"} {
		counted.calls.Store(0)
		s1, _, e1 := r.cli("", "stale", "--json", target)
		legacyCalls := counted.calls.Load()

		counted.calls.Store(0)
		s2, out2, e2 := r.cli("", "stale", "--report", target)
		reportCalls := counted.calls.Load()
		if s1 != 0 || s2 != 0 || e1 != "" || e2 != "" {
			t.Fatalf("%s: s1=%d (%q) s2=%d (%q)", target, s1, e1, s2, e2)
		}
		if reportCalls != legacyCalls {
			t.Fatalf("%s: report made %d drive calls, legacy --json made %d", target, reportCalls, legacyCalls)
		}
		rep := parseStaleReport(t, out2)
		if rep.Status != staleStatusStale || !rep.Stale {
			t.Fatalf("%s: %+v", target, rep)
		}
	}

	// Simulate partial folder scan (More == true) by wrapping History to hit the page limit.
	r.drive = &infiniteHistoryDrive{Drive: r.drive}
	status, out, errOut := r.cli("", "stale", "--report", "reports")
	if status != 0 || errOut != "" {
		t.Fatalf("more scan: status %d err %q", status, errOut)
	}
	rep := parseStaleReport(t, out)
	if rep.Status != staleStatusStale || !rep.Stale || rep.Complete || !rep.More || len(rep.Warnings) == 0 || !strings.Contains(rep.Warnings[0], "Not everything was checked") {
		t.Fatalf("more+stale report: %+v", rep)
	}

	// Reverting the input leaves no known changes, but the scan is still partial.
	r.write("data/in.csv", "1\n")
	status, out, errOut = r.cli("", "stale", "--report", "reports")
	if status != 0 || errOut != "" {
		t.Fatalf("more clean scan: status %d err %q", status, errOut)
	}
	rep = parseStaleReport(t, out)
	if rep.Status != staleStatusPartial || rep.Stale || rep.Complete || !rep.More || len(rep.Warnings) == 0 || !strings.Contains(rep.Warnings[0], "Not everything was checked") {
		t.Fatalf("more partial report: %+v", rep)
	}
}

type infiniteHistoryDrive struct {
	api.Drive
}

func (d *infiniteHistoryDrive) History(ctx context.Context, opt api.HistoryOptions) (api.ChangePage, error) {
	if opt.ID != "" {
		return d.Drive.History(ctx, opt)
	}
	if opt.Before == 0 {
		return api.ChangePage{More: true, Next: 10000, WriterHints: true}, nil
	}
	return api.ChangePage{More: true, Next: opt.Before - 1, WriterHints: true}, nil
}
