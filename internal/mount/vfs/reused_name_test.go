package vfs

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestStatusAfterNameReuse(t *testing.T) {
	const old, moved = "order.txt", "print-order.txt"
	const base = "quantity 400\nfinish matte\n"
	const more = "quantity 1400\nfinish matte\n"
	for _, tc := range []struct {
		name, remote, local string
		warn                bool
	}{
		{"split", more, "quantity 400\nfinish foil\n", true},
		{"same line", more, "quantity 900\nfinish matte\n", true},
		{"copied template", base, "new order\n" + base, false},
		{"same contents", more, more, false},
		{"copy of original", more, base, false},
	} {
		for _, mode := range []string{"atomic", "synced temp", "in-place"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				m := apitest.NewMem("team")
				a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
				save := func(r *rig, path, data string) {
					tmp := map[string]string{"atomic": ".edit.tmp", "synced temp": "edit.new"}[mode]
					if tmp == "" {
						r.do(r.save(path, data))
						return
					}
					r.do(r.save(tmp, data))
					if mode == "synced temp" {
						r.flush()
						temp, err := r.drive.Stat(bg, tmp)
						r.do(err)
						if temp.ID == "" {
							t.Fatal("expected a saved temporary file")
						}
					}
					r.do(r.move(tmp, path))
				}
				a.do(a.save(old, base))
				a.flush()
				b.waitRead(old, base)
				prev, err := b.drive.Stat(bg, old)
				b.do(err)
				a.do(a.move(old, moved))
				a.flush()
				b.waitRead(moved, base)
				if tc.remote != base {
					save(a, moved, tc.remote)
					a.flush()
					// The updated bytes can arrive one change before the shared
					// temporary name disappears. Wait for the whole save.
					seq := a.seq(m)
					b.waitFor("completed save", func() bool { return b.fs.Status().Seq >= seq })
					b.waitRead(moved, tc.remote)
				}
				save(b, old, tc.local)
				b.flush()
				equal(t, "server", server(t, m), map[string]string{old: tc.local, moved: tc.remote})
				next, err := b.drive.Stat(bg, old)
				b.do(err)
				kept, err := b.drive.Stat(bg, moved)
				b.do(err)
				if kept.ID != prev.ID || next.ID == prev.ID {
					t.Fatal("reusing a name must keep two files")
				}
				var want []any
				if tc.warn {
					want = []any{map[string]any{"path": old, "moved": moved, "id": next.ID, "rev": next.Rev, "moved_id": kept.ID, "moved_rev": kept.Rev}}
				}
				check := func(when string) {
					t.Helper()
					status := b.fs.Status()
					data, err := json.Marshal(status)
					b.do(err)
					var got struct{ Reused []any }
					b.do(json.Unmarshal(data, &got))
					x, _ := json.Marshal(got.Reused)
					y, _ := json.Marshal(want)
					if string(x) != string(y) || len(status.Conflicts) != 0 {
						t.Errorf("%s: reused %s, want %s, conflicts %v", when, x, y, status.Conflicts)
					}
				}
				check("saved")
				b.do(b.fs.Close())
				b.open()
				check("reopened")
			})
		}
	}
}

// The other writer's edit can arrive after the save at the old name, and a
// program here that moves a file away itself has seen nothing from elsewhere.
func TestStatusNameReuseOrder(t *testing.T) {
	for _, local := range []bool{false, true} {
		t.Run(map[bool]string{false: "edit after save", true: "moved here"}[local], func(t *testing.T) {
			m := apitest.NewMem("team")
			a, b := newRig(t, m, "ada"), newRig(t, m, "bob")
			a.do(a.save("order.txt", "400\n"))
			a.flush()
			b.waitRead("order.txt", "400\n")
			mover := a
			if local {
				mover = b
			}
			mover.do(mover.move("order.txt", "print-order.txt"))
			mover.flush()
			b.waitRead("print-order.txt", "400\n")
			b.do(b.save("order.txt", "foil\n"))
			b.flush()
			a.waitRead("order.txt", "foil\n")
			a.waitRead("print-order.txt", "400\n")
			a.do(a.save("print-order.txt", "1400\n"))
			a.flush()
			b.waitRead("print-order.txt", "1400\n")
			b.do(b.fs.Close())
			b.fs = nil
			b.open()
			data, err := json.Marshal(b.fs.Status())
			b.do(err)
			if got := strings.Contains(string(data), `"reused"`); got == local {
				t.Errorf("notice=%t: %s", got, data)
			}
		})
	}
}
