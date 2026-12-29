package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
)

type putLookups struct {
	api.Drive
	calls int
	err   error
}

func (d *putLookups) StatID(ctx context.Context, id string) (api.Entry, error) {
	d.calls++
	if d.err != nil {
		return api.Entry{}, d.err
	}
	return d.Drive.StatID(ctx, id)
}

// The last name of a deleted file may already belong to someone else's file.
func TestPutFileIDMovedThenDeleted(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		t.Chdir(t.TempDir())
		const old, last = "team/order.txt", "team/print-order.txt"
		r.write(old, fileIDRead)
		args := append([]string{"put"}, r.get(old, "order.txt")...)
		r.rig.drive = r.watch
		r.rename(old, last)
		r.remove(last)
		r.write(last, fileIDOther)
		want := r.files()

		code, out, msg := r.cli(fileIDSave, append(args, "-", old)...)
		if code != ExitConflict || out != "" || !strings.Contains(msg, "was deleted") ||
			!strings.Contains(msg, "Keep your edit") || strings.Contains(msg, last) || strings.Contains(msg, "Read it") {
			t.Fatalf("refusal: %d %q %q", code, out, msg)
		}
		if len(r.watch.sent) != 1 || r.files() != want {
			t.Fatalf("%d ops, files %q", len(r.watch.sent), r.files())
		}
	})
}

func TestPutFileIDMoved(t *testing.T) {
	for _, tc := range []struct {
		name    string
		move    func(fileIDRig)
		where   string
		during  bool
		lookups int
	}{
		{"renamed", renameRead, "cur/y.txt", false, 0},
		{"renamed during save", renameRead, "cur/y.txt", true, 0},
		{"name reused", fileIDRig.swap, "old/x.txt", false, 1},
		{"name reused during save", fileIDRig.swap, "old/x.txt", true, 0},
		{"deleted and replaced", replaceRead, "", false, 1},
		{"deleted", deleteRead, "", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
				t.Chdir(t.TempDir())
				r.twoFolders()
				args := append([]string{"put"}, r.get("cur/x.txt", "x.txt")...)
				d := &putLookups{Drive: r.watch}
				r.rig.drive = d
				var want string
				move := func() { tc.move(r); want = r.files() }
				if tc.during {
					r.watch.race = move
				} else {
					move()
				}
				code, out, msg := r.cli(fileIDSave, append(args, "-", "cur/x.txt")...)
				const hint = "That file is now at "
				if code != ExitConflict || out != "" || strings.Contains(msg, hint) != (tc.where != "") ||
					tc.where != "" && !strings.Contains(msg, hint+tc.where+".") {
					t.Fatalf("%d %q %q", code, out, msg)
				}
				if d.calls != tc.lookups || r.files() != want || tc.lookups != 0 && len(r.watch.sent) != 0 {
					t.Fatalf("%d lookups, %d ops, files %q", d.calls, len(r.watch.sent), r.files())
				}
			})
		})
	}
}

func TestPutFileIDMovedOutsideFolder(t *testing.T) {
	t.Chdir(t.TempDir())
	base := newRig(t)
	member := base.mem.Open(apitest.Grant{Actor: api.Actor{User: "u2", Name: "Bo"}, Prefix: "team"})
	r := fileIDRig{base, &fileIDDrive{Drive: member}}
	d := &putLookups{Drive: r.watch}
	r.rig.drive = d
	r.write("team/order", fileIDRead)
	args := append([]string{"put"}, r.get("team/order", "order")...)
	args = append(args, "-", "team/order")
	if code, _, msg := r.cli(fileIDSave, args...); code != 0 || d.calls != 0 {
		t.Fatalf("ordinary put: %d %q, %d lookups", code, msg, d.calls)
	}
	r.rename("team/order", "elsewhere/private")
	r.write("team/order", fileIDOther)
	for _, err := range []error{nil, api.Errorf(api.CodeUnavailable, "lookup failed")} {
		d.err = err
		code, out, msg := r.cli(fileIDSave, args...)
		if code != ExitConflict || out != "" || strings.Contains(msg, "private") || strings.Contains(msg, "lookup failed") ||
			strings.Contains(msg, "now at") || len(r.watch.sent) != 1 || r.read("team/order") != fileIDOther {
			t.Fatalf("refusal: %d %q %q, %d ops", code, out, msg, len(r.watch.sent))
		}
	}
}

// A similar spelling may belong to an entirely different file.
func TestPutFileIDMovedWithOtherCase(t *testing.T) {
	eachFileIDRig(t, func(t *testing.T, r fileIDRig) {
		t.Chdir(t.TempDir())
		r.write("team/order.txt", fileIDRead)
		args := append([]string{"put"}, r.get("team/order.txt", "order.txt")...)
		args = append(args, "-", "team/order.txt")
		r.rename("team/order.txt", "team/print-order.txt")
		r.write("team/Order.txt", fileIDOther)
		want := r.files()
		d := &putLookups{Drive: r.watch}
		r.rig.drive = d
		for _, err := range []error{nil, api.Errorf(api.CodeUnavailable, "lookup failed")} {
			d.calls, d.err = 0, err
			code, out, msg := r.cli(fileIDSave, args...)
			if code != ExitNotFound || out != "" || strings.Contains(msg, "team/Order.txt") || strings.Contains(msg, "lookup failed") ||
				strings.Contains(msg, "That file is now at team/print-order.txt.") != (err == nil) {
				t.Fatalf("refusal: %d %q %q", code, out, msg)
			}
			if d.calls != 1 || len(r.watch.sent) != 0 || r.files() != want {
				t.Fatalf("%d lookups, %d ops, files %q", d.calls, len(r.watch.sent), r.files())
			}
		}
	})
}
