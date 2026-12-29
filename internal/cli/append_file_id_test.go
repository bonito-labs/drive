package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// Both paths start with the same bytes and rev. Moving their parent folders
// leaves those unchanged. Only the ID tells a returning writer which is which.
func TestAppendFileIDLoopback(t *testing.T) {
	ctx := t.Context()
	d := newDesk(t)
	const path = "live/log"
	made, err := d.drive.Commit(ctx, api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		previewPut(path, "seed\n"), previewPut("next/log", "seed\n"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	first, second := made.Results[0].Entry, made.Results[1].Entry
	if first.ID == second.ID || first.Rev != second.Rev {
		t.Fatal(first, second)
	}
	d.ok("connect", "claude", "--yes")
	var read api.Entry
	if err := json.Unmarshal([]byte(d.ok("cat", "--json", path).out), &read); err != nil || read.ID != first.ID {
		t.Fatal(read.ID, err)
	}
	if got := d.ask("claude", "read", map[string]any{"path": path}); !strings.Contains(got, "File ID "+read.ID+".") {
		t.Fatal(got)
	}
	check := func(p, id, rows string) {
		t.Helper()
		e, err := d.drive.Stat(ctx, p)
		if err != nil || e.ID != id {
			t.Fatalf("%s: ID %s, want %s, %v", p, e.ID, id, err)
		}
		_, data, err := api.ReadFile(ctx, d.drive, id, 0, 128)
		if err != nil || string(data) != rows {
			t.Fatalf("%s: %q, want %q, %v", p, data, rows, err)
		}
	}
	holds := func(n int) []api.Hold {
		t.Helper()
		h, err := d.drive.Holds(ctx)
		if err != nil || len(h) != n {
			t.Fatalf("got %d holds, want %d, %v", len(h), n, err)
		}
		return h
	}
	d.ok("mv", "live", "old")
	d.ok("mv", "next", "live")
	if e, err := d.drive.Stat(ctx, path); err != nil || e.ID != second.ID || e.Rev != read.Rev {
		t.Fatal(e, read.Rev, err)
	}
	d.ok("rules", "add", "ask-first", "live/")
	d.vars["CLAUDECODE"] = "1"
	if r := bonito(d.vars, "cli", "append", path, "--file-id", read.ID); r.status != ExitConflict || r.out != "" || !strings.Contains(r.errOut, "old/log") {
		t.Errorf("stale CLI append: %+v", r)
	}
	d.vars["CLAUDECODE"] = ""
	args := map[string]any{"path": path, "append": true, "content": "agent", "file_id": read.ID}
	if got := d.ask("claude", "write", args); !strings.Contains(got, "old/log") {
		t.Errorf("stale MCP append: %s", got)
	}
	holds(0)
	check("old/log", first.ID, "seed\n")
	check(path, second.ID, "seed\n")

	// Omission still targets the current occupant, despite the earlier read.
	if r := bonito(d.vars, "cli", "append", path); r.status != 0 {
		t.Fatal(r)
	}
	delete(args, "file_id")
	if got := d.ask("claude", "write", args); !strings.Contains(got, "Do not try another way") {
		t.Fatal(got)
	}
	h := holds(1)[0]
	d.ok("approve", h.ID, "--yes")
	check(path, second.ID, "seed\ncli\nagent\n")

	// A matching ID may ask once, even after other writers added rows.
	d.vars["CLAUDECODE"] = "1"
	if r := bonito(d.vars, "held", "append", path, "--file-id", second.ID); r.status != ExitHeld {
		t.Fatal(r)
	}
	d.vars["CLAUDECODE"] = ""
	h = holds(1)[0]
	check(path, second.ID, "seed\ncli\nagent\n")
	d.ok("approve", h.ID, "--yes")
	const approved = "seed\ncli\nagent\nheld\n"
	check(path, second.ID, approved)

	// Moving the target while a second approval waits invalidates it.
	args["file_id"] = second.ID
	if got := d.ask("claude", "write", args); !strings.Contains(got, "Do not try another way") {
		t.Fatal(got)
	}
	h = holds(1)[0]
	detail, err := d.drive.Held(ctx, h.ID)
	if err != nil || len(detail.Commits) != 1 || len(detail.Commits[0].Ops) != 1 || detail.Commits[0].Ops[0].ID != second.ID {
		t.Fatalf("held the wrong append: %+v, %v", detail, err)
	}
	check(path, second.ID, approved)
	d.ok("mv", "live", "away")
	d.ok("mv", "old", "live")
	detail, err = d.drive.Held(ctx, h.ID)
	if err != nil {
		t.Fatal(err)
	}
	done, err := d.drive.SettleHold(ctx, h.ID, true, detail.Mark)
	if err != nil || done.Stale != 1 || done.Applied != 0 {
		t.Fatal(done, err)
	}
	holds(0)
	check("away/log", second.ID, approved)
	check(path, first.ID, "seed\n")
}

func TestAppendFileIDRetry(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		e := r.write("log", "seed\n")
		stats := 0
		lookups := &putLookups{Drive: onStat{r.watch, "log", func() { stats++ }}}
		r.drive = lookups
		r.watch.race = func() {
			r.watch.race = nil
			r.write("log", "seed\nrow\n")
		}
		status, out, msg := r.cli("row", "append", "--json", "log", "--file-id", e.ID)
		var result api.OpResult
		if status != 0 || json.Unmarshal([]byte(out), &result) != nil || result.Entry.ID != e.ID || result.Entry.Rev != 3 || r.read("log") != "seed\nrow\nrow\n" {
			t.Fatalf("append: %d %q %q, %s", status, out, msg, r.files())
		}
		if stats != 1 || lookups.calls != 0 || len(r.watch.sent) != 2 {
			t.Fatalf("Stat %d, StatID %d, ops %v", stats, lookups.calls, r.watch.sent)
		}
		for _, op := range r.watch.sent {
			if op.ID != e.ID || op.Path != "log" || op.OnConflict != api.Refuse {
				t.Fatal(op)
			}
		}
	})
}

func TestAppendFileIDGone(t *testing.T) {
	for _, action := range []string{"move", "delete"} {
		t.Run(action, func(t *testing.T) {
			eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
				seed := r.write("log", "seed\n")
				r.watch.race = func() {
					r.watch.race = nil
					if action == "move" {
						r.rename("log", "old")
					} else {
						r.remove("log")
					}
				}
				refused := func() {
					t.Helper()
					status, out, msg := r.cli("mine", "append", "log", "--file-id", seed.ID)
					if status != ExitConflict || out != "" || len(r.watch.sent) != 1 || strings.Contains(r.files(), "mine") {
						t.Fatalf("append: %d %q %q, %s, ops %v", status, out, msg, r.files(), r.watch.sent)
					}
				}
				refused() // gone between lookup and commit
				refused() // missing at lookup
				r.write("log", "seed\n")
				refused() // path reused
			})
		})
	}
}

func TestAppendFileIDFlags(t *testing.T) {
	r := newRig(t)
	e := r.write("log", "")
	r.expect(2, "", "file-id", "append", "log", "--file-id=")
	r.expect(2, "", "file-id", "append", "log", "--file-id=other", "--file-id", e.ID)
}

func TestAppendFileIDUnconfirmed(t *testing.T) {
	r := newRig(t)
	e := r.write("log", "")
	d := &offlineAfterSave{Drive: r.drive}
	r.drive = d
	status, out, msg := r.cli("row", "append", "--file-id", e.ID, "log")
	if status != ExitFailed || out != "" || !strings.Contains(msg, "Do not resend") || !strings.Contains(msg, e.ID) || d.retries != 1 || r.read("log") != "row\n" {
		t.Fatalf("unconfirmed append: %d %q %q, %d retries, rows %q", status, out, msg, d.retries, r.read("log"))
	}
}
