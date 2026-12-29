package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

func TestEditFileIDMoved(t *testing.T) {
	for _, tc := range []struct {
		name    string
		move    func(fileIDRig)
		where   string
		during  bool
		lookups int
	}{
		{"renamed", renameRead, "cur/y.txt", false, 1},
		{"renamed during save", renameRead, "cur/y.txt", true, 0},
		{"parent swap", fileIDRig.swap, "old/x.txt", false, 1},
		{"parent swap during save", fileIDRig.swap, "old/x.txt", true, 0},
		{"deleted and replaced", replaceRead, "", false, 1},
		{"deleted during save", deleteRead, "", true, 1},
		{"replaced by folder", func(r fileIDRig) {
			r.swap()
			r.remove("cur/x.txt")
			r.ops(api.Op{Kind: api.OpMkdir, Path: "cur/x.txt"})
		}, "old/x.txt", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
				t.Chdir(t.TempDir())
				r.twoFolders()
				id := r.get("cur/x.txt", "x.txt")[3]
				d := &putLookups{Drive: r.watch}
				r.rig.drive = d
				var want string
				move := func() { tc.move(r); want = r.files() }
				if tc.during {
					r.watch.race = move
				} else {
					move()
				}
				code, out, msg := r.cli("", "edit", "cur/x.txt", "--file-id", id, "--old", "c\nd\n", "--new", "c\nmine\n")
				const hint = "That file is now at "
				if code != ExitConflict || out != "" || !strings.Contains(msg, "no longer at cur/x.txt.") ||
					strings.Contains(msg, hint) != (tc.where != "") ||
					tc.where != "" && !strings.Contains(msg, hint+tc.where+".") ||
					tc.where == "" && !strings.Contains(msg, "Check the path and try again.") {
					t.Fatalf("%d %q %q", code, out, msg)
				}
				wantOps := 0
				if tc.during {
					// edit sends OpMove + OpPut together in a single commit.
					wantOps = 2
				}
				if d.calls != tc.lookups || r.files() != want || len(r.watch.sent) != wantOps {
					t.Fatalf("%d lookups (want %d), %d ops (want %d), files %q", d.calls, tc.lookups, len(r.watch.sent), wantOps, r.files())
				}
			})
		})
	}
}

func TestEditFileIDSuccessMakesNoStatIDLookup(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		t.Chdir(t.TempDir())
		const path = "order.txt"
		r.write(path, "order: 1187\nquantity: 1400\nfinish: foil\n")
		id := r.get(path, "order.txt")[3]
		d := &putLookups{Drive: r.watch}
		r.rig.drive = d
		r.expect(0, "order.txt rev 2\n", "", "edit", path, "--file-id", id, "--old", "\nquantity: 1400\n", "--new", "\nquantity: 400\n")
		if d.calls != 0 || r.read(path) != "order: 1187\nquantity: 400\nfinish: foil\n" {
			t.Fatalf("%d lookups, content %q", d.calls, r.read(path))
		}
	})
}

func TestEditFileIDMovedThenDeleted(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		t.Chdir(t.TempDir())
		const old, last = "team/order.txt", "team/print-order.txt"
		r.write(old, fileIDRead)
		id := r.get(old, "order.txt")[3]
		d := &putLookups{Drive: r.watch}
		r.rig.drive = d
		r.rename(old, last)
		r.remove(last)
		r.write(last, fileIDOther)
		want := r.files()

		code, out, msg := r.cli("", "edit", old, "--file-id", id, "--old", "c\nd\n", "--new", "c\nmine\n")
		if code != ExitConflict || out != "" || !strings.Contains(msg, "Check the path and try again.") ||
			strings.Contains(msg, last) || strings.Contains(msg, "Read it") || len(r.watch.sent) != 0 || r.files() != want {
			t.Fatalf("pre-check refusal: %d %q %q, %d ops", code, out, msg, len(r.watch.sent))
		}
	})

	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		t.Chdir(t.TempDir())
		const old, last = "team/order.txt", "team/print-order.txt"
		r.write(old, fileIDRead)
		id := r.get(old, "order.txt")[3]
		d := &putLookups{Drive: r.watch}
		r.rig.drive = d
		var want string
		r.watch.race = func() {
			r.rename(old, last)
			r.remove(last)
			r.write(last, fileIDOther)
			want = r.files()
		}
		code, out, msg := r.cli("", "edit", old, "--file-id", id, "--old", "c\nd\n", "--new", "c\nmine\n")
		if code != ExitConflict || out != "" || !strings.Contains(msg, "was deleted") ||
			strings.Contains(msg, last) || strings.Contains(msg, "Read it") || d.calls != 0 || len(r.watch.sent) != 2 || r.files() != want {
			t.Fatalf("commit-race refusal: %d %q %q, %d lookups, %d ops", code, out, msg, d.calls, len(r.watch.sent))
		}
	})
}

func TestEditFileIDMovedOutsideFolder(t *testing.T) {
	t.Chdir(t.TempDir())
	base := newRig(t)
	member := base.mem.Open(apitest.Grant{Actor: api.Actor{User: "u2", Name: "Bo"}, Prefix: "team"})
	r := fileIDRig{base, &fileIDDrive{Drive: member}}
	d := &putLookups{Drive: r.watch}
	r.rig.drive = d
	r.write("team/order", fileIDRead)
	id := r.get("team/order", "order")[3]
	if code, _, msg := r.cli("", "edit", "team/order", "--file-id", id, "--old", "c\nd\n", "--new", "c\nmine\n"); code != 0 || d.calls != 0 {
		t.Fatalf("ordinary edit: %d %q, %d lookups", code, msg, d.calls)
	}
	r.rename("team/order", "elsewhere/private")
	r.write("team/order", fileIDOther)
	for _, err := range []error{nil, api.Errorf(api.CodeUnavailable, "lookup failed")} {
		d.err = err
		code, out, msg := r.cli("", "edit", "team/order", "--file-id", id, "--old", "c\nd\n", "--new", "c\nmine\n")
		if code != ExitConflict || out != "" || strings.Contains(msg, "private") || strings.Contains(msg, "lookup failed") ||
			strings.Contains(msg, "now at") || len(r.watch.sent) != 2 || r.read("team/order") != fileIDOther {
			t.Fatalf("refusal: %d %q %q, %d ops", code, out, msg, len(r.watch.sent))
		}
	}
}

func TestEditFileIDMovedWithOtherCase(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		t.Chdir(t.TempDir())
		r.write("team/order.txt", fileIDRead)
		id := r.get("team/order.txt", "order.txt")[3]
		r.rename("team/order.txt", "team/print-order.txt")
		r.write("team/Order.txt", fileIDOther)
		want := r.files()
		d := &putLookups{Drive: r.watch}
		r.rig.drive = d
		for _, err := range []error{nil, api.Errorf(api.CodeUnavailable, "lookup failed")} {
			d.calls, d.err = 0, err
			code, out, msg := r.cli("", "edit", "team/order.txt", "--file-id", id, "--old", "c\nd\n", "--new", "c\nmine\n")
			if code != ExitConflict || out != "" || strings.Contains(msg, "team/Order.txt") || strings.Contains(msg, "lookup failed") ||
				strings.Contains(msg, "That file is now at team/print-order.txt.") != (err == nil) {
				t.Fatalf("refusal: %d %q %q", code, out, msg)
			}
			if d.calls != 1 || len(r.watch.sent) != 0 || r.files() != want {
				t.Fatalf("%d lookups, %d ops, files %q", d.calls, len(r.watch.sent), r.files())
			}
		}
	})
}

func TestEditFileIDBatchMovedAtomicity(t *testing.T) {
	r := newRig(t)
	watch := &fileIDDrive{Drive: r.drive}
	d := &putLookups{Drive: watch}
	r.drive = d
	e := r.write("a.txt", "order: 1187\nquantity: 1400\nfinish: foil\n")
	before := strings.Repeat("x", api.MaxInline+1)
	r.write("b.txt", before)

	// Matching batch succeeds with zero StatID lookups.
	okBatch := fmt.Sprintf(`[{"path":"b.txt","old":"x","new":"y","all":true},
		{"path":"a.txt","file_id":%q,"old":"\nquantity: 1400\n","new":"\nquantity: 400\n"}]`, e.ID)
	if code, _, msg := r.cli(okBatch, "edit", "--json-edits", "-"); code != 0 || d.calls != 0 {
		t.Fatalf("matching batch: %d %q, %d lookups", code, msg, d.calls)
	}

	// Move a.txt and leave an identical replacement; batch refuses before uploading b.txt.
	moved := r.read("a.txt")
	r.drive = onMissing{d, func() { t.Fatal("started uploading b.txt before checking a.txt") }}
	e2, err := r.seed.Stat(t.Context(), "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.seed.Commit(t.Context(), api.CommitRequest{Key: api.NewKey(), Ops: []api.Op{
		{Kind: api.OpMove, ID: e2.ID, Path: "a.txt", Base: e2.Rev, To: "moved/a.txt"},
	}}); err != nil {
		t.Fatal(err)
	}
	r.write("a.txt", moved)
	sentBefore := len(watch.sent)
	badBatch := fmt.Sprintf(`[{"path":"b.txt","old":"y","new":"z","all":true},
		{"path":"a.txt","file_id":%q,"old":"\nquantity: 400\n","new":"\nquantity: 500\n"}]`, e.ID)
	code, out, msg := r.cli(badBatch, "edit", "--json-edits", "-")
	if code != ExitConflict || out != "" || !strings.Contains(msg, "That file is now at moved/a.txt.") ||
		d.calls != 1 || len(watch.sent) != sentBefore ||
		r.read("a.txt") != moved || r.read("moved/a.txt") != moved || r.read("b.txt") != strings.Repeat("y", len(before)) {
		t.Fatalf("moved batch: %d %q %q, %d lookups, %d ops", code, out, msg, d.calls, len(watch.sent)-sentBefore)
	}
}

func TestEditFileIDStaleHintAndRerun(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		t.Chdir(t.TempDir())
		const body = "order: 1187\nquantity: 1400\nfinish: foil\n"
		r.write("cur/order.txt", body)
		id := r.get("cur/order.txt", "order.txt")[3]
		r.rename("cur/order.txt", "first/order.txt")
		r.write("cur/order.txt", body)

		code, out, msg := r.cli("", "edit", "cur/order.txt", "--file-id", id, "--old", "\nquantity: 1400\n", "--new", "\nquantity: 400\n")
		if code != ExitConflict || out != "" || !strings.Contains(msg, "That file is now at first/order.txt.") {
			t.Fatalf("first refusal: %d %q %q", code, out, msg)
		}

		// The file moves again before the writer retries at the hinted path.
		r.rename("first/order.txt", "final/order.txt")
		r.write("first/order.txt", body)

		code, out, msg = r.cli("", "edit", "first/order.txt", "--file-id", id, "--old", "\nquantity: 1400\n", "--new", "\nquantity: 400\n")
		if code != ExitConflict || out != "" || !strings.Contains(msg, "That file is now at final/order.txt.") {
			t.Fatalf("stale hint refusal: %d %q %q", code, out, msg)
		}

		// Rerun at the fresh location succeeds and leaves both replacements intact.
		r.expect(0, "final/order.txt rev 6\n", "", "edit", "final/order.txt", "--file-id", id, "--old", "\nquantity: 1400\n", "--new", "\nquantity: 400\n")
		if r.read("final/order.txt") != "order: 1187\nquantity: 400\nfinish: foil\n" ||
			r.read("cur/order.txt") != body || r.read("first/order.txt") != body {
			t.Fatal(r.files())
		}
	})
}

func TestEditWithoutFileIDUnrelatedBehavior(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		const body = "order: 1187\nquantity: 1400\nfinish: foil\n"
		r.write("order.txt", body)
		r.rename("order.txt", "moved-order.txt")
		r.write("order.txt", body)
		r.expect(0, "order.txt rev 4\n", "", "edit", "order.txt", "--old", "\nquantity: 1400\n", "--new", "\nquantity: 400\n")
		if r.read("order.txt") != "order: 1187\nquantity: 400\nfinish: foil\n" || r.read("moved-order.txt") != body {
			t.Fatal(r.files())
		}
	})
}
