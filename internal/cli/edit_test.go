package cli

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestManyEditOneFile(t *testing.T) {
	for _, n := range []int{8, 32} {
		r := newRig(t)
		each := 25
		if raceDetector {
			each = 3
		}
		var start, end strings.Builder
		for i := range n * each {
			fmt.Fprintf(&start, "task %04d: open\n", i)
			fmt.Fprintf(&end, "task %04d: done\n", i)
		}
		r.write("board", start.String())
		var mu sync.Mutex
		var slowest time.Duration
		var wg sync.WaitGroup
		for who := range n {
			wg.Go(func() {
				for j := range each {
					i := j*n + who
					began := time.Now()
					status, _, errOut := r.cli("", "edit", "board", "--old", fmt.Sprintf("%04d: open", i), "--new", fmt.Sprintf("%04d: done", i))
					mu.Lock()
					slowest = max(slowest, time.Since(began))
					mu.Unlock()
					if status != 0 {
						t.Errorf("edit %d: status %d, %s", i, status, errOut)
					}
				}
			})
		}
		wg.Wait()
		t.Logf("%d edits by %d at once, the slowest took %s", n*each, n, slowest.Round(time.Millisecond))
		if r.read("board") != end.String() {
			t.Errorf("%d writers: the file is not as the edits make it", n)
		}
	}
}

func TestOneOfTwoWinsTheSameText(t *testing.T) {
	r := newRig(t)
	for range 20 {
		r.write("a", "owner: nobody\n")
		var status [2]int
		var said [2]string
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Go(func() {
				status[i], _, said[i] = r.cli("", "edit", "a", "--old", "nobody", "--new", fmt.Sprint("writer ", i))
			})
		}
		wg.Wait()
		winner := 0
		if status[0] != 0 {
			winner = 1
		}
		if status[winner] != 0 || status[1-winner] == 0 || !strings.Contains(said[1-winner], "not found") {
			t.Fatalf("%v %q", status, said)
		}
		if got := r.read("a"); got != fmt.Sprintf("owner: writer %d\n", winner) {
			t.Fatalf("%q", got)
		}
	}
}
