package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"
)

// Like the cause of signal.NotifyContext, this matches through Is.
type copyInterrupt string

func (s copyInterrupt) Error() string   { return string(s) }
func (s copyInterrupt) Is(e error) bool { return e == context.Canceled }

func TestCopyStopped(t *testing.T) {
	stop := context.Canceled
	block := errors.Join(nil, stop)
	database := errors.Join(stop, nil, nil)
	both := fmt.Errorf("copy: %w", errors.Join(block, database))
	body := fmt.Errorf("copying block: %w", copyInterrupt("interrupt signal received"))
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"finished", nil, false},
		{"block", block, true},
		{"database", database, true},
		{"nested", both, true},
		{"signal", body, true},
		{"signal with disk error", errors.Join(body, fs.ErrPermission), false},
		{"disk", fs.ErrPermission, false},
		{"failed read", errors.Join(fs.ErrPermission, block), false},
		{"failed rollback", errors.Join(both, fmt.Errorf("rollback: %w", fs.ErrPermission)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if copyStopped(stop, tc.err) != tc.want {
				t.Fatal("wrong cancellation report for", tc.err)
			}
			if copyStopped(nil, tc.err) {
				t.Fatal("reported a stop on an active context")
			}
		})
	}
}
