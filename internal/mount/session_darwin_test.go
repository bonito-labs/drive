package mount

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
	"github.com/bonito-labs/drive/internal/apitest"
	"github.com/bonito-labs/drive/internal/mount/fsys"
	"github.com/bonito-labs/drive/internal/mount/vfs"
)

type sessionHost struct {
	done                chan struct{}
	detachErr, closeErr error
}

func (h *sessionHost) attach(context.Context, *vfs.FS, string, Options) (host, error) {
	return h, nil
}
func (*sessionHost) id() string                           { return "fake" }
func (*sessionHost) notify(fsys.Event)                    {}
func (h *sessionHost) gone() <-chan struct{}              { return h.done }
func (h *sessionHost) detach(context.Context, bool) error { return h.detachErr }
func (h *sessionHost) close() error                       { return h.closeErr }

func sessionOptions(t *testing.T, base string) Options {
	t.Helper()
	mounts(t)
	d := apitest.NewMem("team").Open(apitest.Grant{Owner: true})
	return Options{Dir: filepath.Join(base, "folder"), State: filepath.Join(base, "state"),
		Connect: func(context.Context) (api.Drive, error) { return d, nil }}
}

func checkSessions(t *testing.T, state string, want int) []string {
	t.Helper()
	got, err := Interrupted(state)
	if err != nil || len(got) != want {
		t.Fatalf("warnings = %q, %v, want %d", got, err, want)
	}
	return got
}

func TestInterruptedMountExit(t *testing.T) {
	// Let the OS release the active marker and journal locks. No host mounts.
	if os.Getenv("BONITO_TEST_SESSION_EXIT") == "1" {
		dir, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		opt := sessionOptions(t, dir)
		m, err := startWithHost(t.Context(), opt, (&sessionHost{}).attach)
		if err != nil {
			t.Fatal(err)
		}
		if m.Status().Unsent != 0 {
			t.Fatal("unexpected pending changes")
		}
		os.Exit(72)
	}
	base := t.TempDir()
	opt := sessionOptions(t, base)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestInterruptedMountExit$")
	cmd.Dir = base
	cmd.Env = append(os.Environ(), "BONITO_TEST_SESSION_EXIT=1")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 72 {
		t.Fatalf("child: %v %s", err, out)
	}
	if got, err := vfs.Waiting(opt.State); err != nil || len(got) != 0 {
		t.Fatalf("journal: %q, %v", got, err)
	}
	first := checkSessions(t, opt.State, 1)[0]
	ctx := t.Context()
	if err := Clear(ctx, opt.State); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		m, err := startWithHost(ctx, opt, (&sessionHost{}).attach)
		if err != nil {
			t.Fatal(err)
		}
		if got := checkSessions(t, opt.State, 1)[0]; got != first {
			t.Fatalf("changed warning: %q", got)
		}
		if i == 0 {
			if err := m.Detach(ctx, false); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := m.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	review, err := FindReview(opt.State, first, false)
	if review == nil || err != nil {
		t.Fatalf("review available: %t, %v", review != nil, err)
	}
	if err := review(); err != nil {
		t.Fatal(err)
	}
	if got := checkSessions(t, opt.State, 1)[0]; got == first {
		t.Fatal("wrong warning was dismissed")
	}
}

func TestInterruptedMountTeardown(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int
	}{
		{"ordinary", 0}, {"busy then retry", 0}, {"Finder eject", 0}, {"read only", 0},
		{"forced", 1}, {"failed detach", 1}, {"no detach", 1}, {"failed host close", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			opt := sessionOptions(t, t.TempDir())
			h := &sessionHost{done: make(chan struct{})}
			if tc.name == "read only" {
				opt.Connect = func(context.Context) (api.Drive, error) {
					return apitest.NewMem("team").Open(apitest.Grant{ReadOnly: true}), nil
				}
			}
			m, err := startWithHost(ctx, opt, h.attach)
			if err != nil {
				t.Fatal(err)
			}
			if tc.name != "read only" {
				info, err := m.session.Stat()
				if err != nil || info.Mode().Perm() != 0o600 || info.Size() != 0 {
					t.Fatalf("marker = %v, %v", info, err)
				}
				id := strings.TrimPrefix(info.Name(), "check-save-")
				if review, err := FindReview(opt.State, id, false); review != nil || err != nil {
					t.Fatalf("review of live session: %t, %v", review != nil, err)
				}
			}
			checkSessions(t, opt.State, 0)
			switch tc.name {
			case "Finder eject":
				close(h.done)
			case "read only", "no detach":
			case "failed detach":
				h.detachErr = syscall.EIO
				if !errors.Is(m.Detach(ctx, false), syscall.EIO) {
					t.Fatal("expected detach failure")
				}
			default:
				if tc.name == "busy then retry" {
					h.detachErr = syscall.EBUSY
					if !errors.Is(m.Detach(ctx, false), ErrInUse) {
						t.Fatal("expected busy")
					}
					checkSessions(t, opt.State, 0)
					h.detachErr = nil
				}
				if tc.name == "failed host close" {
					h.closeErr = syscall.EIO
				}
				if err := m.Detach(ctx, tc.name == "forced"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := m.Close(ctx); !errors.Is(err, h.closeErr) {
				t.Fatalf("close: %v", err)
			}
			checkSessions(t, opt.State, tc.want)
		})
	}
}

func TestInterruptedMountSetup(t *testing.T) {
	opt := sessionOptions(t, t.TempDir())
	ctx := t.Context()
	if err := os.Mkdir(opt.State, 0o700); err != nil {
		t.Fatal(err)
	}
	// A prior warning must survive every kind of setup failure.
	prior, err := markSession(opt.State)
	if err != nil {
		t.Fatal(err)
	}
	if err := prior.Close(); err != nil {
		t.Fatal(err)
	}
	original := checkSessions(t, opt.State, 1)
	for _, when := range []string{"record", "attach", "exposed"} {
		t.Run(when, func(t *testing.T) {
			undone := false
			opt.BeforeAttach = func() (func() error, error) {
				if when == "record" {
					return nil, syscall.ENOSPC
				}
				return func() error { undone = true; return nil }, nil
			}
			_, err := startWithHost(ctx, opt, func(context.Context, *vfs.FS, string, Options) (host, error) {
				if when == "record" {
					t.Fatal("attached without record")
				}
				marks, err := filepath.Glob(filepath.Join(opt.State, "check-save-*"))
				if err != nil || len(marks) != 2 {
					t.Fatalf("before attach: %q, %v", marks, err)
				}
				checkSessions(t, opt.State, 1)
				if when == "exposed" {
					return nil, errors.Join(syscall.ENOSPC, errExposed)
				}
				return nil, syscall.ENOSPC
			})
			if !errors.Is(err, syscall.ENOSPC) || undone != (when == "attach") {
				t.Fatalf("setup: %v, undo=%v", err, undone)
			}
			want := 1
			if when == "exposed" {
				want = 2
			}
			if !slices.Contains(checkSessions(t, opt.State, want), original[0]) {
				t.Fatal("lost prior warning")
			}
			if _, err := vfs.Waiting(opt.State); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(opt.Dir); !os.IsNotExist(err) {
				t.Fatalf("mount folder left behind: %v", err)
			}
		})
	}
}

type sessionOffline struct{ api.Drive }

func (sessionOffline) Commit(context.Context, api.CommitRequest) (api.CommitResult, error) {
	return api.CommitResult{}, api.Errorf(api.CodeUnavailable, "offline")
}

func TestInterruptedMountJournalClose(t *testing.T) {
	for _, tc := range []struct {
		name     string
		warnings int
	}{{"pending", 0}, {"failed close", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			fail := tc.warnings != 0
			ctx := t.Context()
			opt := sessionOptions(t, t.TempDir())
			d, _ := opt.Connect(ctx)
			opt.Connect = func(context.Context) (api.Drive, error) { return sessionOffline{d}, nil }
			m, err := startWithHost(ctx, opt, (&sessionHost{}).attach)
			if err != nil {
				t.Fatal(err)
			}
			a, err := m.files.Create(ctx, fsys.Root, "pending", 0o600, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.files.Write(ctx, a.Ino, []byte("pending bytes"), 0); err != nil {
				t.Fatal(err)
			}
			if err := m.files.Sync(ctx, a.Ino); err != nil {
				t.Fatal(err)
			}
			if fail {
				// Fail the real journal's final dirty-node transaction.
				db, err := sql.Open("sqlite", filepath.Join(opt.State, "journal.db"))
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.Exec("CREATE TRIGGER fail BEFORE INSERT ON nodes BEGIN SELECT RAISE(ABORT,'failed final save'); END")
				if err = errors.Join(err, db.Close()); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.Detach(ctx, false); err != nil {
				t.Fatal(err)
			}
			expired, cancel := context.WithCancel(ctx)
			cancel()
			left, err := m.Close(expired)
			if left != 1 || (err != nil) != fail || fail && !strings.Contains(err.Error(), "failed final save") {
				t.Fatalf("left=%d, close: %v", left, err)
			}
			if got, err := vfs.Waiting(opt.State); err != nil || !slices.Equal(got, []string{"pending"}) {
				t.Fatalf("journal: %q, %v", got, err)
			}
			checkSessions(t, opt.State, tc.warnings)
		})
	}
}

func TestInterruptedMountReviewRechecksMarker(t *testing.T) {
	state := t.TempDir()
	id := "abcde234567a"
	path := filepath.Join(state, "check-save-"+id)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	review, err := FindReview(state, id, false)
	if err != nil || review == nil {
		t.Fatalf("find review: %v", err)
	}
	busy, err := os.OpenFile(path, os.O_RDWR|syscall.O_EXLOCK|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	if err := review(); err == nil {
		t.Fatal("dismissed a marker that was still locked")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}
