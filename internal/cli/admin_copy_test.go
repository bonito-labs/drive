package cli

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/store"
)

// Trigger Ctrl-C at a particular on-disk state, without a signal or a timer.
type cancelCopy struct {
	context.Context
	at    string
	once  sync.Once
	stop  context.CancelFunc
	touch bool
	err   error
}

func (c *cancelCopy) Err() error {
	if _, err := os.Lstat(c.at); err == nil {
		c.once.Do(func() {
			if c.touch {
				past := time.Unix(1000000000, 0)
				c.err = os.Chtimes(c.at, past, past)
			}
			c.stop()
		})
	}
	return c.Context.Err()
}

func TestAdminCopyCancellation(t *testing.T) {
	from := t.TempDir()
	s, err := store.Open(from, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(from, "name"), []byte("desk\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"backup", "restore"} {
		for _, phase := range []string{"before", "rollback failed", "after"} {
			t.Run(command+"/"+phase, func(t *testing.T) {
				to := t.TempDir()
				var out, diagnostics bytes.Buffer
				env := Env{Stdout: &out, Stderr: &diagnostics, Getenv: func(string) string { return "" }}
				database := filepath.Join(to, "bonito.db")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				interrupted := &cancelCopy{Context: ctx, at: database, stop: cancel}
				switch phase {
				case "before":
					cancel()
				case "rollback failed":
					interrupted.at, interrupted.touch = filepath.Join(to, "name"), true
				}
				var err error
				if command == "backup" {
					err = adminBackup(interrupted, env, []string{"--data", from, to})
				} else {
					err = adminRestore(interrupted, env, []string{"--data", to, from})
				}
				if ctx.Err() == nil || interrupted.err != nil {
					t.Fatal("missed the requested cancellation point:", ctx.Err(), interrupted.err)
				}
				_, stat := os.Stat(database)
				switch phase {
				case "before":
					if err == nil || !strings.Contains(err.Error(), "Stopped before the end") || !errors.Is(stat, fs.ErrNotExist) {
						t.Fatal("missing cancellation guidance:", err, stat)
					}
				case "rollback failed":
					if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "changed again") || !errors.Is(stat, fs.ErrNotExist) {
						t.Fatal("rollback failure was hidden:", err, stat)
					}
					if data, err := os.ReadFile(interrupted.at); err != nil || string(data) != "desk\n" {
						t.Fatal("lost the independently changed file:", err)
					}
				case "after":
					want := "Backed up to"
					if command == "restore" {
						want = "Restored to"
					}
					if err != nil || stat != nil || !strings.Contains(out.String(), want) {
						t.Fatal("misreported a completed copy:", err, stat, out.String())
					}
				}
			})
		}
	}
}
