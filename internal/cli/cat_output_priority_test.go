package cli

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

type shortCatBlock struct{ api.Drive }

func (shortCatBlock) ReadBlock(context.Context, string, int64, int64) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("one\nt")), nil
}

type failedCatOutput struct{}

func (failedCatOutput) Write([]byte) (int, error) { return 0, io.ErrShortWrite }

func TestCatOutputFailureAfterShortRead(t *testing.T) {
	r := newRig(t)
	r.write("notes.txt", "one\ntwo\n")
	r.drive = shortCatBlock{r.drive}
	for _, args := range [][]string{
		{"cat", "notes.txt"},
		{"cat", "--json", "--lines", "1:1", "notes.txt"},
	} {
		var stderr strings.Builder
		env := Env{Stdout: failedCatOutput{}, Stderr: &stderr, Getenv: func(string) string { return "" }}
		status := run(t.Context(), env, args)
		if status != ExitFailed || stderr.String() != "bonito cat: short write\n" {
			t.Errorf("%q: status %d, stderr %q", args, status, stderr.String())
		}
	}
}

func TestCatKeepsOutputStatusAcrossBlocks(t *testing.T) {
	r := newRig(t)
	e := r.write("two", strings.Repeat("a", api.BlockSize)+"b")
	m, err := r.drive.Manifest(t.Context(), e.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	r.drive = cutRead{r.drive, m.Blocks[1], func(context.Context) (io.ReadCloser, error) {
		return nil, api.Errorf(api.CodeForbidden, "Denied.")
	}}
	var stderr strings.Builder
	env := Env{Stdout: failedCatOutput{}, Stderr: &stderr, Getenv: func(string) string { return "" }}
	status := run(t.Context(), env, []string{"cat", "--bytes", "-2", "two"})
	if status != ExitFailed || stderr.String() != "bonito cat: short write\n" {
		t.Errorf("status %d, stderr %q", status, stderr.String())
	}
}

type stopBeforeCat struct {
	api.Drive
	cancel context.CancelFunc
}

func (d stopBeforeCat) Stat(ctx context.Context, p string) (api.Entry, error) {
	if p == "b" {
		d.cancel()
		return api.Entry{}, ctx.Err()
	}
	return d.Drive.Stat(ctx, p)
}

func TestCatStoppedBeforeReading(t *testing.T) {
	r := newRig(t)
	r.write("a", "first")
	for _, args := range [][]string{{"cat", "b"}, {"cat", "a", "b"}, {"cat", "--json", "b"}} {
		ctx, cancel := context.WithCancel(t.Context())
		r.drive = stopBeforeCat{r.seed, cancel}
		var out, diag strings.Builder
		status := run(ctx, Env{Stdout: &out, Stderr: &diag, Getenv: func(string) string { return "" }}, args)
		cancel()
		want := ""
		if args[1] == "a" {
			want = "first"
		}
		if status != ExitFailed || out.String() != want || diag.String() != "bonito cat: Stopped before the requested output was complete.\n" {
			t.Errorf("%v: status %d, stdout %q, stderr %q", args, status, out.String(), diag.String())
		}
	}
}
