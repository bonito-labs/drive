package cli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestMoveRemoveFileIDReusedPath(t *testing.T) {
	for _, cmd := range []string{"mv", "rm"} {
		for _, when := range []string{"before", "during"} {
			t.Run(cmd+"/"+when, func(t *testing.T) {
				r := newPreviewRig(t)
				r.askFirst()
				r.ops(previewPut("cur/a", "same"), previewPut("b/a", "same"))
				watch := &fileIDDrive{Drive: r.robot("")}
				r.drive = watch
				id := r.get("cur/a", filepath.Join(t.TempDir(), "a"))[3]
				args := []string{cmd, "cur/a", "--file-id", id}
				if cmd == "mv" {
					args = append(args, "archive/")
				}

				// Swapping the parents preserves both the content and the file revision.
				wantOps := 0
				if when == "before" {
					r.rename("cur", "old")
					r.expect(ExitConflict, "", "now at old/a", args...)
					r.rename("b", "cur")
				} else {
					watch.race = r.swap
					wantOps = 1
				}
				r.expect(ExitConflict, "", "now at old/a", args...)
				if len(watch.sent) != wantOps {
					t.Fatalf("unexpected operations: %+v", watch.sent)
				}
				old, err := r.seed.Stat(t.Context(), "old/a")
				if err != nil || old.ID != id {
					t.Fatal(old, err)
				}
				now, err := r.seed.Stat(t.Context(), "cur/a")
				if err != nil || now.ID == id || now.Rev != old.Rev || now.CID != old.CID {
					t.Fatal(now, err)
				}
				if holds, err := r.seed.Holds(t.Context()); err != nil || len(holds) != 0 {
					t.Fatal(holds, err)
				}

				// A matching request still needs the normal approval.
				watch.race = nil
				args[1] = "old/a"
				if status, out, msg := r.cli("", args...); status != ExitHeld || out != "" {
					t.Fatalf("matching request: %d %q %q", status, out, msg)
				}
			})
		}
	}
}

func TestMoveRemoveFileIDCurrentVersion(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		first := r.write("a", "before")
		r.write("a", "after")
		r.write("folder/b", "b")
		d := &putLookups{Drive: r.watch}
		r.drive = d
		r.expect(0, "a -> folder/a\n", "", "mv", "a", "folder", "--file-id", first.ID)
		if r.read("folder/a") != "after" {
			t.Fatal(r.files())
		}
		r.expect(0, "", "Deleted folder/a.", "rm", "--file-id="+first.ID, "folder/a")
		if d.calls != 0 || r.files() != "folder/b=b" {
			t.Fatalf("%d ID lookups, files %q", d.calls, r.files())
		}
	})
}

func TestMoveRemoveFileIDRaces(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		e := r.write("a", "one")
		r.write("folder/b", "two")
		r.watch.race = func() {
			r.rename("folder", "away")
			r.write("folder/c", "three")
		}
		r.expect(ExitConflict, "", "folder", "mv", "--file-id", e.ID, "a", "folder")
		if r.read("a") != "one" {
			t.Fatal(r.files())
		}

		r.watch.race = func() {
			r.remove("a")
			r.write("a", "new")
		}
		r.expect(ExitConflict, "", "no longer at a", "rm", "--json", "a", "--file-id", e.ID)
		if r.read("a") != "new" {
			t.Fatal(r.files())
		}
	})
}

func TestMoveRemoveFileIDConcurrentEdit(t *testing.T) {
	for _, cmd := range []string{"mv", "rm"} {
		t.Run(cmd, func(t *testing.T) {
			eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
				e := r.write("a", "first")
				r.watch.race = func() { r.write("a", "second") }
				args := []string{cmd, "--file-id", e.ID, "a"}
				if cmd == "mv" {
					args = append(args, "archive/")
				}
				code, out, msg := r.cli("", args...)
				if code != ExitConflict || out != "" || msg == "" || r.files() != "a=second" {
					t.Fatalf("status %d, stdout %q, stderr %q, files %q", code, out, msg, r.files())
				}
			})
		})
	}
}

func TestMoveRemoveFileIDUsage(t *testing.T) {
	r := newRig(t)
	e := r.write("dir/a", "x")
	dir, err := r.seed.Stat(t.Context(), "dir")
	if err != nil {
		t.Fatal(err)
	}
	before := r.seq()
	r.expect(ExitUsage, "", "get --json", "mv", "dir/a", "b", "--file-id=")
	r.expect(ExitUsage, "", "nonempty id", "mv", "dir/a", "b", "--file-id", " \t ")
	r.expect(ExitUsage, "", "nonempty id", "rm", "dir/a", "--file-id", " \t ")
	r.expect(ExitUsage, "", "get --json", "rm", "dir/a", "--file-id", e.ID, "--file-id=other")
	r.expect(ExitUsage, "", "one source file", "mv", "--file-id", e.ID, "dir/a", "b", "folder/")
	r.expect(ExitUsage, "", "one file", "rm", "--file-id", e.ID, "dir/a", "b")
	r.expect(ExitUsage, "", "without -r", "rm", "--file-id", e.ID, "-r", "dir/a")
	r.expect(ExitUsage, "", "is a folder", "mv", "--file-id", dir.ID, "dir", "folder/")
	r.expect(ExitUsage, "", "is a folder", "rm", "--file-id", dir.ID, "dir")
	if r.seq() != before {
		t.Fatal("changed the drive")
	}
}

func TestMoveFileIDDestinationReplaced(t *testing.T) {
	for _, to := range []string{"archive", "archive/", "archive/final", "archive/new/", "archive/new/final"} {
		t.Run(to, func(t *testing.T) {
			eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
				original := r.write("draft", "one")
				r.write("archive/b", "two")
				r.watch.race = func() {
					r.rename("archive", "away")
					r.write("archive/c", "three")
				}
				if code, out, msg := r.cli("", "mv", "--json", "--file-id", original.ID, "draft", to); code != ExitConflict || out != "" || msg == "" {
					t.Errorf("status %d, stdout %q, stderr %q", code, out, msg)
				}
				if got := r.files(); got != "archive/c=three away/b=two draft=one" {
					t.Errorf("moved into a replacement folder: %s", got)
				}
			})
		})
	}
}

func TestMoveRemoveFileIDOutsideFolder(t *testing.T) {
	for _, cmd := range []string{"mv", "rm"} {
		t.Run(cmd, func(t *testing.T) {
			r := newPreviewRig(t)
			watch := &fileIDDrive{Drive: r.robot("team")}
			r.drive = watch
			id := r.get("team/cur/x.txt", filepath.Join(t.TempDir(), "x"))[3]
			args := []string{cmd, "--file-id", id, "team/cur/x.txt"}
			if cmd == "mv" {
				args = append(args, "team/y.txt")
			}
			watch.race = func() {
				r.rename("team/cur", "private")
				r.rename("spare", "team/cur")
			}
			code, out, msg := r.cli("", args...)
			if code != ExitConflict || out != "" || msg == "" || strings.Contains(msg, "private") {
				t.Fatalf("status %d, stdout %q, stderr %q", code, out, msg)
			}
			if r.read("private/x.txt") != fileIDRead || r.read("team/cur/x.txt") != fileIDOther {
				t.Fatal(r.files())
			}
		})
	}
}

// A suggested new path can itself be reused before the caller retries.
// Use the ID from the first read throughout, including after a successful move.
func TestMoveRemoveFileIDSavedID(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		r.write("inbox/plan", "original")
		code, out, msg := r.cli("", "cat", "--json", "inbox/plan")
		var read api.Entry
		if code != 0 || json.Unmarshal([]byte(out), &read) != nil || read.ID == "" {
			t.Fatalf("read: %d %q %q", code, out, msg)
		}
		r.rename("inbox", "reviewed")
		first := r.write("inbox/plan", "first")
		r.expect(ExitConflict, "", "now at reviewed/plan", "rm", "--file-id", read.ID, "inbox/plan")
		r.rename("reviewed", "final")
		second := r.write("reviewed/plan", "second")
		r.expect(ExitConflict, "", "now at final/plan", "mv", "--file-id", read.ID, "reviewed/plan", "archive/")
		if len(r.watch.sent) != 0 {
			t.Fatalf("sent a stale request: %+v", r.watch.sent)
		}

		occupied := r.write("archive/plan", "taken")
		r.expect(ExitConflict, "", "already there", "mv", "--file-id", read.ID, "final/plan", "archive/")

		// Only the move is printed, even when a parent check is in the commit.
		code, out, msg = r.cli("", "mv", "--file-id", read.ID, "--json", "final/plan", "archive/new/")
		var moved api.OpResult
		if code != 0 || msg != "" || json.Unmarshal([]byte(out), &moved) != nil || moved.Outcome != api.Applied ||
			moved.Entry.ID != read.ID || moved.Entry.Path != "archive/new/plan" {
			t.Fatalf("move: %d %q %q", code, out, msg)
		}
		r.expect(0, "", "Deleted archive/new/plan.", "rm", "--file-id", read.ID, "archive/new/plan")
		for _, want := range []api.Entry{first, second, occupied} {
			if got, err := r.seed.Stat(t.Context(), want.Path); err != nil || got.ID != want.ID || got.Rev != want.Rev {
				t.Fatalf("replacement changed: %+v %v", got, err)
			}
		}
		if got := r.files(); got != "archive/plan=taken inbox/plan=first reviewed/plan=second" {
			t.Fatal(got)
		}
	})
}
