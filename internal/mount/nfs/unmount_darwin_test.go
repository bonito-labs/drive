package nfs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/mount/points"
)

// Whatever the table says, only the mount that was asked for is taken away.
func TestUnmountOnlyOurs(t *testing.T) {
	const ours, other = "127.0.0.1:/00112233445566778899aabbccddeeff/Team", "127.0.0.1:/ffeeddccbbaa99887766554433221100/Other"
	var table []points.Point
	var ran []string
	fail := func() error { return nil }
	oldList, oldRun := points.List, run
	defer func() { points.List, run = oldList, oldRun }()
	points.List = func() ([]points.Point, error) { return table, nil }
	run = func(_ context.Context, name string, args ...string) error {
		ran = append(ran, name+" "+strings.Join(args, " "))
		return fail()
	}
	check := func(what string, ok bool, want ...string) {
		t.Helper()
		ran = nil
		if err := Unmount(t.Context(), ours, true); (err == nil) != ok || !slices.Equal(ran, want) {
			t.Errorf("%s: %v, ran %q, want %q", what, err, ran, want)
		}
	}
	root, disk := points.Point{ID: "/dev/disk1", Dir: "/"}, points.Point{ID: "/dev/disk2", Dir: "/no/such/a"}
	mine := points.Point{ID: ours, Dir: "/no/such/a", Ours: true}

	table = []points.Point{root, disk, {ID: other, Dir: "/no/such/b", Ours: true}}
	check("gone", true)
	table = []points.Point{root, mine}
	check("there", true, "/sbin/umount -f /no/such/a")
	table = []points.Point{root, mine, disk}
	check("covered by a disk", false)
	table = []points.Point{root, mine}
	fail = func() error { table = []points.Point{root, disk}; return errors.New("busy") }
	check("replaced meanwhile", true, "/sbin/umount -f /no/such/a")
}
