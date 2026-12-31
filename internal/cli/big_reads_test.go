package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// laggedReads takes a second for each block.
type laggedReads struct {
	api.Drive
	mu          sync.Mutex
	asked       int
	flying, top int
}

func (d *laggedReads) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	d.mu.Lock()
	d.asked++
	d.flying++
	d.top = max(d.top, d.flying)
	d.mu.Unlock()
	defer func() { d.mu.Lock(); d.flying--; d.mu.Unlock() }()
	select {
	case <-time.After(time.Second):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return d.Drive.ReadBlock(ctx, hash, offset, length)
}

func randomText(size int, seed byte) string {
	b := make([]byte, size)
	rand.NewChaCha8([32]byte{seed}).Read(b)
	return string(b)
}

// firstOnly stops after the first write, as a pipe to head does.
type firstOnly struct{ n int }

func (w *firstOnly) Write(p []byte) (int, error) {
	if w.n > 0 {
		return 0, errors.New("closed")
	}
	w.n += len(p)
	return len(p), nil
}

type closedOutput struct{}

func (closedOutput) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestCatReadsAhead(t *testing.T) {
	r := newRig(t)
	content := randomText(13*api.BlockSize, 1)
	r.write("big", content)
	slow := &laggedReads{Drive: r.drive}
	r.drive = slow
	cat := func(t *testing.T, w io.Writer, args ...string) (int, time.Duration) {
		*slow = laggedReads{Drive: slow.Drive}
		start := time.Now()
		env := Env{Stdin: strings.NewReader(""), Stdout: w, Stderr: io.Discard, Getenv: func(string) string { return "" }}
		status := run(t.Context(), env, append([]string{"cat"}, args...))
		return status, time.Since(start)
	}
	synctest.Test(t, func(t *testing.T) {
		var out bytes.Buffer
		status, took := cat(t, &out, "big")
		if status != 0 || out.String() != content || slow.asked != 13 || slow.top > 6 || took >= 4*time.Second {
			t.Errorf("status %d, %d bytes, %d asks, %d at once, %s", status, out.Len(), slow.asked, slow.top, took)
		}
		out.Reset()
		status, _ = cat(t, &out, "--bytes", "100-4194400", "big")
		if status != 0 || out.String() != content[100:4194401] || slow.asked != 2 {
			t.Errorf("range: status %d, %d bytes, %d asks", status, out.Len(), slow.asked)
		}
		// Output that is closed during the first block costs no more than that block.
		if status, _ = cat(t, closedOutput{}, "big"); status != ExitFailed || slow.asked != 1 {
			t.Errorf("closed: status %d, %d asks", status, slow.asked)
		}
		if status, took = cat(t, &firstOnly{}, "big"); status != ExitFailed || slow.asked > 8 || took > 2*time.Second {
			t.Errorf("closed later: status %d, %d asks, %s", status, slow.asked, took)
		}
	})
}

func TestExportReadsSeveralBlocksOfAFileAtOnce(t *testing.T) {
	for _, files := range []int{1, 5} {
		r := newRig(t)
		content := make([]string, files)
		for i := range content {
			content[i] = randomText(6*api.BlockSize+1, byte(i))
			r.write("big"+string(rune('0'+i)), content[i])
		}
		slow := &laggedReads{Drive: r.drive}
		r.drive = slow
		dir := filepath.Join(t.TempDir(), "copy")
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			var errOut bytes.Buffer
			env := Env{Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: &errOut, Getenv: func(string) string { return "" }}
			status := run(t.Context(), env, []string{"export", dir})
			want := time.Duration(2*(files+1)/2) * time.Second
			if took := time.Since(start); status != 0 || slow.asked != 7*files || slow.top > exportBlocks || took > want+time.Second {
				t.Errorf("%d files: status %d %s, %d asks, %d at once, %s", files, status, errOut.String(), slow.asked, slow.top, took)
			}
		})
		for i := range content {
			got, err := os.ReadFile(filepath.Join(dir, "big"+string(rune('0'+i))))
			if err != nil || string(got) != content[i] {
				t.Errorf("%d bytes, %v", len(got), err)
			}
		}
	}
}
