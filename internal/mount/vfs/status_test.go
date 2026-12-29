package vfs

import (
	"fmt"
	"slices"
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestStatusNamesTheFirstFew(t *testing.T) {
	t.Parallel()
	a := newRig(t, apitest.NewMem("team"), "ada")
	a.drive.partition(true)
	var want []string
	for i := range 30 {
		name := fmt.Sprintf("%02d", i)
		a.do(a.save(name, name))
		if want = append(want, name); i%2 == 0 {
			ino, err := a.walk(name)
			a.do(err)
			a.fs.mu.Lock()
			a.fs.nodes[ino].problem = "refused"
			a.fs.mu.Unlock()
		}
	}
	s := a.fs.Status()
	if s.Unsent != 30 || !slices.Equal(s.UnsentPaths, want[:20]) {
		t.Errorf("%d unsent, named %v", s.Unsent, s.UnsentPaths)
	}
	if s.Refused != 15 || len(s.Problems) != 15 || !slices.IsSortedFunc(s.Problems, func(a, b Problem) int { return slices.Compare([]byte(a.Path), []byte(b.Path)) }) {
		t.Errorf("%d refused, named %v", s.Refused, s.Problems)
	}
}
