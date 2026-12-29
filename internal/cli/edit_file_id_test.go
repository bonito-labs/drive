package cli

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestEditFileIDBeforeFirstLookup(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		const path = "print-order.txt"
		r.write(path, "quantity: 1400\n")
		id := r.get(path, filepath.Join(t.TempDir(), "order"))[3]
		r.rename(path, "away.txt")
		check := func() {
			t.Helper()
			before, seq := r.files(), r.seq()
			stats := 0
			r.drive = onStat{r.watch, path, func() { stats++ }}
			r.expect(ExitConflict, "", "no longer at "+path, "edit", path, "--file-id", id, "--old", "1400", "--new", "400")
			if stats != 1 {
				t.Fatalf("got %d path lookups, want one", stats)
			}
			if len(r.watch.sent) != 0 || r.seq() != seq || r.files() != before {
				t.Fatalf("unexpected save: %s at %d", r.files(), r.seq())
			}
		}
		check()
		replacement := r.write(path, "quantity: 1400\n")
		check()
		r.expect(0, "print-order.txt rev 4\n", "", "edit", path, "--file-id", replacement.ID, "--old", "1400", "--new", "400")
		if r.read(path) != "quantity: 400\n" || r.read("away.txt") != "quantity: 1400\n" {
			t.Fatal(r.files())
		}
	})
}

func TestEditFileIDRetriesSameFile(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		e := r.write("a", "old")
		r.watch.race = func() {
			r.watch.race = nil
			r.write("a", "old and old")
		}
		status, out, msg := r.cli("", "edit", "a", "--file-id", e.ID, "--old", "old", "--new", "new", "--all")
		if status != 0 || len(r.watch.sent) != 2 || r.read("a") != "new and new" {
			t.Fatalf("edit: %d %q %q, %d ops, file %q", status, out, msg, len(r.watch.sent), r.read("a"))
		}
	})
}

func TestEditFileIDBatch(t *testing.T) {
	r := newRig(t)
	e := r.write("a", "x")
	before := strings.Repeat("x", api.MaxInline+1)
	r.write("b", before)
	batch := func(id string) string {
		return fmt.Sprintf(`[{"path":"b","old":"x","new":"y","all":true},
			{"path":"a","old":"x","new":"y"},
			{"path":"/a","old":"y","new":"z","file_id":%q},
			{"path":"./a","old":"z","new":"done"}]`, id)
	}
	// A stale ID on a later file must stop even the first file's upload.
	original := r.drive
	r.drive = onMissing{original, func() { t.Fatal("started uploading b before checking a") }}
	status, out, msg := r.cli(batch("other"), "edit", "--json-edits", "-")
	r.drive = original
	if status != ExitConflict || out != "" || r.read("a") != "x" || r.read("b") != before {
		t.Fatalf("mismatched batch: %d %q %q", status, out, msg)
	}
	status, out, msg = r.cli(batch(e.ID), "edit", "--json-edits", "-")
	if status != 0 || r.read("a") != "done" || r.read("b") != strings.Repeat("y", len(before)) {
		t.Fatalf("matching batch: %d %q %q", status, out, msg)
	}
}

func TestEditFileIDUsage(t *testing.T) {
	r := newRig(t)
	r.write("a", "x")
	r.expect(2, "", "get --json", "edit", "a", "--file-id=", "--old=x", "--new=y")
	r.expect(2, "", "file-id", "edit", "a", "--file-id=a", "--file-id=b", "--old=x", "--new=y")
	r.expect(2, "", "file-id", "edit", "--json-edits", "-", "--file-id=a")
	for _, bad := range []string{
		`[{"path":"a","old":"x","new":"y","file_id":""}]`,
		`[{"path":"a","old":"x","new":"y","file_id":null}]`,
		`[{"path":"a","old":"x","new":"y","file_id":1}]`,
		`[{"path":"a","old":"x","new":"y","file_id":"a","file_id":"b"}]`,
		`[{"path":"a","old":"x","new":"y","file_id":"a"},{"path":"./a","old":"y","new":"z","file_id":"b"}]`,
	} {
		status, out, msg := r.cli(bad, "edit", "--json-edits", "-")
		if status != 2 || out != "" || !strings.Contains(msg, "file_id") {
			t.Errorf("batch: %d %q %q", status, out, msg)
		}
	}
}
