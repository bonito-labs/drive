package store

import (
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// A job that fails takes back only what it wrote, wherever it is in its batch.
func TestFailedJobLeavesNoTrace(t *testing.T) {
	s := fresh(t)
	for failing := range 3 {
		if err := s.SetSetting(bg, "base", "x"); err != nil {
			t.Fatal(err)
		}
		// The writer waits in the first job until the others are most likely queued.
		queued, done := make(chan struct{}), make(chan error, 4)
		hooks := make(chan int, 4)
		started := make(chan struct{})
		run := func(i int) {
			done <- s.write(bg, func(x *txn) error {
				if i == 0 {
					close(started)
					<-queued
				}
				x.onCommit(func() { hooks <- i })
				if err := x.exec(`INSERT INTO meta (key, value) VALUES (?, 'x')`, i); err != nil {
					return err
				}
				if i == failing {
					return api.Errorf(api.CodeInvalid, "no")
				}
				return nil
			})
		}
		go run(0)
		<-started
		for i := 1; i < 3; i++ {
			go run(i)
		}
		time.Sleep(5 * time.Millisecond)
		close(queued)
		failed := 0
		for range 3 {
			if err := <-done; err != nil {
				failed++
				if api.CodeOf(err) != api.CodeInvalid {
					t.Error(err)
				}
			}
		}
		if failed != 1 || len(hooks) != 2 {
			t.Errorf("job %d fails: %d failed, %d hooks ran", failing, failed, len(hooks))
		}
		if err := s.write(bg, func(x *txn) error {
			for i := range 3 {
				n, err := x.run(`DELETE FROM meta WHERE key = ?`, i)
				if err != nil {
					return err
				}
				if (n == 1) != (i != failing) {
					t.Errorf("job %d fails: job %d wrote %d rows", failing, i, n)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
