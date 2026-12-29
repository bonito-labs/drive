package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// screen is a terminal that stdout and stderr share.
type screen struct {
	mu    sync.Mutex
	text  string
	want  string
	shown chan struct{}
}

func (s *screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	had := strings.Contains(s.text, s.want)
	s.text += string(p)
	if !had && strings.Contains(s.text, s.want) {
		close(s.shown)
	}
	return len(p), nil
}

// slowBlocks takes one block and keeps the next until wait returns.
type slowBlocks struct {
	api.Drive
	turn chan struct{}
	wait func()
}

func (d *slowBlocks) PutBlock(ctx context.Context, hash string, data []byte) error {
	select {
	case d.turn <- struct{}{}:
	default:
		d.wait()
	}
	return d.Drive.PutBlock(ctx, hash, data)
}

func TestPutProgress(t *testing.T) {
	oldAfter, oldTerminal := progressAfter, isOutTerminal
	t.Cleanup(func() { progressAfter, isOutTerminal = oldAfter, oldTerminal })
	progressAfter = 0
	dir := t.TempDir()
	file := filepath.Join(dir, "big")
	data := append(bytes.Repeat([]byte("a"), api.BlockSize), bytes.Repeat([]byte("b"), api.BlockSize)...)
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	const line = "\r\x1b[KUploading: 0 files saved, 4.2 MB sent"
	for _, args := range [][]string{{"put", file, "big"}, {"put", "-r", dir, "/"}} {
		r := newRig(t)
		s := &screen{want: line, shown: make(chan struct{})}
		isOutTerminal = func(w io.Writer) bool { return w == io.Writer(s) }
		r.drive = &slowBlocks{r.drive, make(chan struct{}, 1), func() {
			select {
			case <-s.shown:
			case <-time.After(30 * time.Second):
				t.Error("no progress was shown")
			}
		}}
		env := Env{Stdin: strings.NewReader(""), Stdout: s, Stderr: s, Getenv: func(string) string { return "" }}
		if status := run(t.Context(), env, args); status != 0 {
			t.Errorf("%q: status %d", args, status)
		}
		before, after, _ := strings.Cut(s.text, " rev 1\n")
		if at := strings.LastIndex(before, "\r\x1b[K"); at < 0 || strings.Contains(before[at:], "Uploading") {
			t.Errorf("%q: the result is not on a line of its own: %q", args, s.text)
		}
		if after != "" && !strings.HasSuffix(after, "\r\x1b[K") {
			t.Errorf("%q leaves something on the terminal: %q", args, s.text)
		}
	}
}

func TestPutProgressIsOnlyForAPerson(t *testing.T) {
	oldAfter, oldTerminal := progressAfter, isOutTerminal
	t.Cleanup(func() { progressAfter, isOutTerminal = oldAfter, oldTerminal })
	progressAfter = 0
	file := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(file, make([]byte, api.MaxInline+1), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		terminal bool
		args     []string
	}{{false, []string{"put", file}}, {true, []string{"put", "--json", file}}} {
		r := newRig(t)
		isOutTerminal = func(io.Writer) bool { return tt.terminal }
		r.drive = &slowBlocks{r.drive, make(chan struct{}), func() { time.Sleep(500 * time.Millisecond) }}
		if status, _, errOut := r.cli("", tt.args...); status != 0 || errOut != "" {
			t.Errorf("%q: status %d, stderr %q", tt.args, status, errOut)
		}
	}
}
