package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

func TestStaleCommand(t *testing.T) {
	d := newDesk(t)
	d.at("team", "data/sales.csv", "north,1\nsouth,2\n")
	d.at("team", "data/costs.csv", "rent,3\n")
	d.vars["BONITO_SESSION"] = "maker"
	d.reads("team", "data/sales.csv", "north,1\nsouth,2\n")
	d.reads("team", "data/costs.csv", "rent,3\n")
	d.at("team", "reports/q3.md", "3 in all\n")
	d.exits(0, "No changes found in the recorded inputs checked", "stale")

	d.vars["BONITO_SESSION"] = "other"
	d.at("team", "data/costs.csv", "rent,3\r\n")
	if r := d.ok("stale"); r.out != "" || !strings.Contains(r.errOut, "Left out 1 change") {
		t.Fatalf("%+v", r)
	}
	d.exits(0, "changed   data/costs.csv", "stale", "--all")
	for _, args := range [][]string{{"stale", "reports/q3.md"}, {"stale", "--json"}, {"history", "--stale", "--json"}} {
		r := d.ok(args...)
		if r.out != "" || !strings.Contains(r.errOut, "Left out 1 changed input") || !strings.Contains(r.errOut, "bonito stale --all") {
			t.Fatalf("%v: %+v", args, r)
		}
	}

	d.at("team", "data/sales.csv", "north,9\nsouth,2\n")
	for _, args := range [][]string{{"stale"}, {"stale", "reports"}, {"history", "--stale"}} {
		r := d.ok(args...)
		if !strings.HasPrefix(r.out, "reports/q3.md") || !strings.Contains(r.out, "    changed   data/sales.csv  by ") || strings.Contains(r.out, "costs") {
			t.Fatalf("%v: %+v", args, r)
		}
	}
	if r := d.ok("stale"); !strings.HasPrefix(r.out, "reports/q3.md  (Ada (laptop), just now)\n") {
		t.Fatalf("%q", r.out)
	}
	for _, args := range [][]string{{"stale", "reports/q3.md"}, {"stale", "--text"}} {
		r := d.ok(args...)
		if !strings.Contains(r.errOut, "Left out 1 changed input") || !strings.Contains(r.out, "in session maker wrote it") || !strings.Contains(r.out, "-north,1\n+north,9\n") || strings.Contains(r.out, "costs") {
			t.Fatalf("%v: %+v", args, r)
		}
	}
	var o history.Origin
	if err := json.Unmarshal([]byte(d.ok("stale", "--json").out), &o); err != nil || o.Entry.Path != "reports/q3.md" || !o.Changed {
		t.Fatal(o, err)
	}
	// An agent's report that a person moved is still judged by who wrote it.
	delete(d.vars, "BONITO_SESSION")
	d.ok("mv", "reports/q3.md", "q3.md")
	d.exits(0, "changed   data/sales.csv", "stale")
	d.exits(0, "has no recorded inputs available to check", "stale", "data/sales.csv")
	d.exits(ExitNotFound, "nope", "stale", "nope")
}

func TestStaleReadLimit(t *testing.T) {
	r := newRig(t)
	// A full read list can resolve to just one input. The commit does
	// not say whether the session also read something earlier.
	var reads []api.Read
	for i := range api.MaxReads {
		e := r.write("data", fmt.Sprint(i))
		reads = append(reads, api.Read{ID: e.ID, Rev: e.Rev})
	}
	for _, n := range []int{0, api.MaxReads - 1, api.MaxReads} {
		dir := fmt.Sprintf("out%d", n)
		path := dir + "/report"
		_, err := r.drive.Commit(t.Context(), api.CommitRequest{
			Key: api.NewKey(), Session: "writer", Reads: reads[len(reads)-n:],
			Ops: []api.Op{{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 1, Inline: []byte("x")}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{dir, path} {
			status, out, note := r.cli("", "stale", "--all", "--json", name)
			if status != 0 || out != "" ||
				strings.Contains(note, "Earlier reads may be missing") != (n == api.MaxReads) ||
				strings.Contains(strings.ToLower(note), "no recorded inputs") != (n == 0) {
				t.Errorf("%s: status %d, %d output bytes, %q", name, status, len(out), note)
			}
		}
	}
}

// TestStaleScale measures a drive of 20,000 files of which 200 have inputs.
// Run it with BONITO_SCALE=1.
func TestStaleScale(t *testing.T) {
	if os.Getenv("BONITO_SCALE") == "" {
		t.Skip("set BONITO_SCALE=1")
	}
	for _, batch := range []int{api.MaxOps, 1} {
		t.Run(fmt.Sprintf("%d files a commit", batch), func(t *testing.T) {
			d := newDesk(t)
			drive, err := d.owner.Open(t.Context(), "team")
			if err != nil {
				t.Fatal(err)
			}
			commit := func(reads []api.Read, ops ...api.Op) []api.OpResult {
				session := ""
				if reads != nil {
					session = "agent"
				}
				done, err := drive.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Session: session, Reads: reads, Ops: ops})
				if err != nil {
					t.Fatal(err)
				}
				return done.Results
			}
			put := func(path, text string, base int64) api.Op {
				return api.Op{Kind: api.OpPut, Path: path, Base: base, Content: &api.Content{Size: int64(len(text)), Inline: []byte(text)}}
			}
			var ops []api.Op
			var first []api.Entry
			for i := range 19800 {
				ops = append(ops, put(fmt.Sprintf("data/%02d/%d.csv", i%50, i), fmt.Sprintln(i), 0))
				if len(ops) == batch || i == 19799 {
					for _, r := range commit(nil, ops...) {
						if len(first) < 600 {
							first = append(first, r.Entry)
						}
					}
					ops = ops[:0]
				}
			}
			for i := range 200 {
				var reads []api.Read
				for _, e := range first[3*i : 3*i+3] {
					reads = append(reads, api.Read{ID: e.ID, Rev: e.Rev})
				}
				commit(reads, put(fmt.Sprintf("reports/%d.md", i), "report\n", 0))
			}
			for i := range 200 {
				e := first[3*i]
				commit(nil, put(e.Path, "changed\n", e.Rev))
			}
			for range 3 {
				start := time.Now()
				r := d.ok("stale", "--drive", "team")
				listed := strings.Count(r.out, "\nreports/") + 1
				if t.Logf("%v, %d listed", time.Since(start), listed); listed != 200 {
					t.Fatal(r.errOut)
				}
			}
		})
	}
}
