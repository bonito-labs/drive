package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bonito-labs/drive/internal/api"
)

// cancelling ends the command's context at a chosen step of a commit.
type cancelling struct {
	api.Drive
	cancel        func()
	commits, stop int
	answer        func() (api.CommitResult, error) // what the last commit does instead of saving
}

func (d *cancelling) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if d.commits++; d.commits < d.stop {
		return d.Drive.Commit(ctx, req)
	}
	d.cancel()
	if d.answer != nil {
		return d.answer()
	}
	return d.Drive.Commit(context.WithoutCancel(ctx), req)
}

// interrupt runs a command whose context ends as it does on Ctrl-C.
func (r *rig) interrupt(stdin io.Reader, start func(cancel func()), args ...string) (int, string, string) {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.t.Context())
	defer cancel()
	start(cancel)
	var out, errOut bytes.Buffer
	status := make(chan int, 1)
	go func() {
		status <- run(ctx, Env{Stdin: stdin, Stdout: &out, Stderr: &errOut, Getenv: func(string) string { return "" }}, args)
	}()
	select {
	case got := <-status:
		return got, out.String(), errOut.String()
	case <-time.After(30 * time.Second):
		r.t.Fatalf("%q is still running after it was cancelled", args)
		return 0, "", ""
	}
}

// cancelOnRead ends the context once somebody waits for input that never comes.
type cancelOnRead struct {
	io.Reader
	cancel func()
}

func (c *cancelOnRead) Read(p []byte) (int, error) {
	c.cancel()
	return c.Reader.Read(p)
}

func TestPutStopsWhileStdinIsSilent(t *testing.T) {
	r := newRig(t)
	silent, w := io.Pipe()
	defer w.Close()
	in := &cancelOnRead{Reader: silent}
	status, out, errOut := r.interrupt(in, func(cancel func()) { in.cancel = cancel }, "put", "-", "a.txt")
	if status != ExitFailed || out != "" || errOut != "bonito put: Stopped. Nothing was uploaded.\n" {
		t.Errorf("status %d, stdout %q, stderr %q", status, out, errOut)
	}
}

func TestPutStoppedWhileSavingDoesNotGuess(t *testing.T) {
	lost := func() (api.CommitResult, error) { return api.CommitResult{}, context.Canceled }
	refused := func() (api.CommitResult, error) {
		return api.CommitResult{}, &api.Error{Code: api.CodeUnavailable, Message: "gone", Op: -1}
	}
	dir := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name   string
		answer func() (api.CommitResult, error)
		args   []string
		errOut string
	}{
		{"one file", lost, []string{"put", filepath.Join(dir, "a"), "x.txt"},
			"bonito put: Stopped while saving x.txt, so it may or may not be saved. Check before you try again.\n"},
		{"folder", lost, []string{"put", "-r", dir, "up"},
			"bonito put: Stopped while saving 2 files, so they may or may not be saved. Check before you try again.\n"},
		{"folder, connection lost", refused, []string{"put", "-r", dir, "up"},
			"bonito put: Stopped while saving 2 files, so they may or may not be saved. Check before you try again.\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			d := &cancelling{Drive: r.drive, stop: 1, answer: tt.answer}
			r.drive = d
			status, out, errOut := r.interrupt(strings.NewReader(""), func(cancel func()) { d.cancel = cancel }, tt.args...)
			if status != ExitFailed || out != "" || errOut != tt.errOut {
				t.Errorf("status %d, stdout %q, stderr %q", status, out, errOut)
			}
		})
	}
}

// A folder of more than one commit, cancelled while the second is on its way.
func TestPutFolderStoppedCountsWhatWasSaved(t *testing.T) {
	dir := t.TempDir()
	for i := range maxFilesPerCommit + 1 {
		if err := os.WriteFile(filepath.Join(dir, "f"+strings.Repeat("x", i/26)+string(rune('a'+i%26))), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		stop    int
		last    string
		status  int
		results int
	}{
		{1, "500 files were uploaded before this.\nbonito put: Stopped before everything was uploaded.\n", ExitFailed, 500},
		// The answer to the last commit came in spite of the cancel.
		{2, "", 0, 501},
	} {
		r := newRig(t)
		d := &cancelling{Drive: r.drive, stop: tt.stop}
		r.drive = d
		status, out, errOut := r.interrupt(strings.NewReader(""), func(cancel func()) { d.cancel = cancel }, "put", "-r", dir, "up")
		if status != tt.status || strings.Count(out, "\n") != tt.results || errOut != tt.last {
			t.Errorf("stop %d: status %d, %d results, stderr %q", tt.stop, status, strings.Count(out, "\n"), errOut)
		}
	}
}

// What is held can still be approved, so it must not be called stopped.
func TestPutStoppedStillSaysThatItIsHeld(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"put", filepath.Join(dir, "a"), "a.txt"}, {"put", "-r", dir, "up"}} {
		r := newRig(t)
		d := &cancelling{Drive: r.drive, stop: 1, answer: func() (api.CommitResult, error) {
			return api.CommitResult{}, &api.Error{Code: api.CodeHeld, Message: "A person has to approve it.", Op: -1}
		}}
		r.drive = d
		status, _, errOut := r.interrupt(strings.NewReader(""), func(cancel func()) { d.cancel = cancel }, args...)
		if status != ExitHeld || !strings.HasSuffix(errOut, "A person has to approve it.\n") {
			t.Errorf("%q: status %d, stderr %q", args, status, errOut)
		}
	}
}
