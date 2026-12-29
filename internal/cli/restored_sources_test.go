package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/history"
)

func TestRestoredSourceCommands(t *testing.T) {
	const path = "reports/out"
	r := newRig(t)
	source := r.write("private/input", "1")
	save := func(d api.Drive, op api.Op, reads ...api.Read) api.Entry {
		t.Helper()
		done, err := d.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Reads: reads, Ops: []api.Op{op}})
		if err != nil {
			t.Fatal(err)
		}
		return done.Results[0].Entry
	}
	put := api.Op{Kind: api.OpPut, Path: path, Content: &api.Content{Size: 1, Inline: []byte("A")}}
	read := api.Read{ID: source.ID, Rev: source.Rev}
	first := save(r.seed, put, read)
	r.write(source.Path, "2")
	restore := func(stamp time.Time) {
		put.Base, put.ModTime = r.write(path, "B").Rev, &stamp
		save(r.drive, put)
		save(r.drive, api.Op{Kind: api.OpRestore, ID: first.ID, Base: r.write(path, "C").Rev, RestoreRev: first.Rev})
	}
	restore(first.ModTime.Add(time.Hour))
	for _, args := range [][]string{{"history", "--inputs", path}, {"stale", path}, {"stale", "reports"}} {
		status, out, note := r.cli("", args...)
		if status != 0 || note != "" || !strings.Contains(out, source.Path) || !strings.Contains(out, "Ann") {
			t.Fatalf("%v: %d %q %q", args, status, out, note)
		}
		status, out, note = r.cli("", append([]string{args[0], "--json"}, args[1:]...)...)
		var o history.Origin
		if err := json.Unmarshal([]byte(out), &o); err != nil || status != 0 || note != "" || strings.Contains(out, "incomplete") ||
			o.Commit.Seq != first.Rev || !o.Changed || len(o.Inputs) != 1 || o.Inputs[0].ID != source.ID {
			t.Fatalf("%v: %q %q %v", args, out, note, err)
		}
	}

	restore(first.ModTime)
	const warning = path + " was restored at revision 11. The original writer and inputs are unknown. Check the sources manually.\n"
	r.expect(0, warning, "", "history", "--inputs", path)
	status, out, note := r.cli("", "history", "--json", "--inputs", path)
	var o history.Origin
	if err := json.Unmarshal([]byte(out), &o); err != nil || status != 0 || note != "" || !o.Incomplete || o.Entry.Rev != 11 ||
		o.Commit.Seq != 0 || o.Inputs == nil || len(o.Inputs) != 0 || strings.Contains(out, "private") || strings.Contains(out, source.ID) {
		t.Fatalf("ambiguous history: %q %q %v", out, note, err)
	}
	for _, args := range [][]string{{"stale", path}, {"stale", "--json", path}, {"stale", "--all", "reports"}, {"stale", "--text", "reports"}, {"history", "--stale", "--json", "reports"}} {
		if status, out, note := r.cli("", args...); status != 0 || out != "" || note != warning {
			t.Fatalf("%v: %d %q %q", args, status, out, note)
		}
	}

	// Keep the JSON stream restricted to confirmed changes in a mixed folder.
	put.Path, put.Base = "reports/other", 0
	other := save(r.seed, put, read)
	status, out, note = r.cli("", "stale", "--json", "reports")
	var stale history.Origin
	if err := json.Unmarshal([]byte(out), &stale); err != nil || status != 0 || note != warning || stale.Entry.ID != other.ID || !stale.Changed {
		t.Fatalf("mixed folder: %q %q %v", out, note, err)
	}
}
