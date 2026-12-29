package fuse

import (
	"os/exec"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/mount/points"
)

// Whatever the table says, only the mount that was asked for is taken away.
func TestUnmountOnlyOurs(t *testing.T) {
	var table []points.Point
	var went []string
	oldList, oldUnmount, oldOutput := points.List, unmount, output
	defer func() { points.List, unmount, output = oldList, oldUnmount, oldOutput }()
	points.List = func() ([]points.Point, error) { return table, nil }
	unmount = func(dir string, _ int) error { went = append(went, dir); return nil }
	output = func(cmd *exec.Cmd) ([]byte, error) {
		went = append(went, cmd.Args[len(cmd.Args)-1])
		return nil, nil
	}
	root, disk := points.Point{ID: "0:1", Dir: "/"}, points.Point{ID: "0:7", Dir: "/no/such/a"}
	mine := points.Point{ID: "0:7", Dir: "/no/such/a", Ours: true}
	for _, c := range []struct {
		what  string
		table []points.Point
		ok    bool
		want  []string
	}{
		{"gone", []points.Point{root}, true, nil},
		{"another kind has the number", []points.Point{root, disk}, true, nil},
		{"there", []points.Point{root, mine}, true, []string{"/no/such/a"}},
		{"covered", []points.Point{root, mine, {ID: "0:9", Dir: "/no/such/a"}}, false, nil},
	} {
		table, went = c.table, nil
		if err := Unmount(t.Context(), "0:7", true); (err == nil) != c.ok || !slices.Equal(went, c.want) {
			t.Errorf("%s: %v, took %q away, want %q", c.what, err, went, c.want)
		}
	}
	went = nil
	s := &Server{device: "0:7", done: make(chan struct{})}
	close(s.done)
	table = []points.Point{root, mine}
	if err := s.Unmount(t.Context(), true); err != nil || went != nil {
		t.Errorf("a mount that ended took away the next one with its number: %v %q", err, went)
	}
}
