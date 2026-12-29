package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// afterCommit runs then once, when the first commit has succeeded.
type afterCommit struct {
	api.Drive
	then *func()
}

func (d afterCommit) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	done, err := d.Drive.Commit(ctx, req)
	if f := *d.then; err == nil && f != nil {
		*d.then = nil
		f()
	}
	return done, err
}

// secondCommitFails fails in a way that is not retried.
type secondCommitFails struct {
	api.Drive
	n *int
}

func (d secondCommitFails) Commit(ctx context.Context, req api.CommitRequest) (api.CommitResult, error) {
	if *d.n++; *d.n == 2 {
		return api.CommitResult{}, errors.New("the link was lost")
	}
	return d.Drive.Commit(ctx, req)
}

type onStat struct {
	api.Drive
	path string
	then func()
}

func (d onStat) Stat(ctx context.Context, p string) (api.Entry, error) {
	if p == d.path {
		d.then()
	}
	return d.Drive.Stat(ctx, p)
}

type onMissing struct {
	api.Drive
	then func()
}

func (d onMissing) MissingBlocks(ctx context.Context, hashes []string) ([]string, error) {
	d.then()
	return d.Drive.MissingBlocks(ctx, hashes)
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// partialFiles makes n one-byte files in a folder named up, f000 and on.
func partialFiles(t *testing.T, n int) (string, []string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "up")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := make([]string, n)
	for i := range files {
		files[i] = filepath.Join(dir, fmt.Sprintf("f%03d", i))
		partialWrite(t, files[i], ".")
	}
	return dir, files
}

func partialWrite(t *testing.T, file, text string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Error(err)
	}
}

func partialRemove(t *testing.T, file string) {
	t.Helper()
	if err := os.Remove(file); err != nil {
		t.Error(err)
	}
}

// listedAs is what put prints for the first n of the files under up.
func (r *rig) listedAs(n int) string {
	r.t.Helper()
	var out strings.Builder
	for i := range n {
		p := fmt.Sprintf("up/f%03d", i)
		e, err := r.seed.Stat(r.t.Context(), p)
		if err != nil {
			r.t.Fatal(err)
		}
		fmt.Fprintf(&out, "%s rev %d\n", p, e.Rev)
	}
	return out.String()
}

// partial checks the status, all of stdout, parts of stderr and that stderr
// does not say nothing was uploaded unless that is one of the parts.
func (r *rig) partial(status int, stdout func() string, parts []string, args ...string) {
	r.t.Helper()
	got, out, errOut := r.cli("", args...)
	if want := stdout(); got != status || out != want {
		r.t.Errorf("status %d, want %d; stdout has %d bytes, want %d", got, status, len(out), len(want))
	}
	nothing := false
	for _, part := range parts {
		nothing = nothing || part == "Nothing was uploaded."
		if !strings.Contains(errOut, part) {
			r.t.Errorf("stderr lacks %q: %q", part, errOut)
		}
	}
	if !nothing && strings.Contains(errOut, "Nothing was uploaded") {
		r.t.Errorf("stderr says nothing was uploaded: %q", errOut)
	}
}

// The last file but one is still unsent when the last is read, so two files
// more than a commit holds are needed.
func TestPutPartialFileGoneAfterCommit(t *testing.T) {
	r := newRig(t)
	_, files := partialFiles(t, maxFilesPerCommit+2)
	last := files[len(files)-1]
	then := func() { partialRemove(t, last) }
	r.drive = afterCommit{r.drive, &then}
	r.partial(1, func() string { return r.listedAs(maxFilesPerCommit) },
		[]string{"500 files were uploaded before this.", last}, append(append([]string{"put"}, files...), "up/")...)
}

func TestPutPartialConflictAfterCommit(t *testing.T) {
	r := newRig(t)
	_, files := partialFiles(t, maxFilesPerCommit+2)
	last := files[len(files)-1]
	r.write("up/"+filepath.Base(last), ".")
	then := func() { partialWrite(t, last, "changed") }
	r.drive = afterCommit{r.drive, &then}
	r.partial(ExitConflict, func() string { return r.listedAs(maxFilesPerCommit) },
		[]string{"500 files were uploaded before this.", "is already there"}, append(append([]string{"put"}, files...), "up/")...)
}

func TestPutPartialNothingSent(t *testing.T) {
	r := newRig(t)
	_, files := partialFiles(t, 2)
	r.drive = onStat{r.drive, "up/f001", func() { partialRemove(t, files[1]) }}
	r.partial(1, func() string { return "" }, []string{"Nothing was uploaded.", files[1]}, "put", files[0], files[1], "up/")
	r.drive = r.seed
	r.expect(3, "", "nothing there", "stat", "up/f000")
	r.expect(3, "", "nothing there", "stat", "up/f001")
}

func TestPutPartialCountsOnlyNewFiles(t *testing.T) {
	for _, form := range []string{"files", "folder"} {
		t.Run(form, func(t *testing.T) {
			r := newRig(t)
			dir, files := partialFiles(t, maxFilesPerCommit+1)
			// All but the last of the first commit are on the drive already.
			seed := append(append([]string{"put"}, files[:maxFilesPerCommit-1]...), "up/")
			if status, _, errOut := r.cli("", seed...); status != 0 {
				t.Fatal(status, errOut)
			}
			n := 0
			r.drive = secondCommitFails{r.drive, &n}
			args := []string{"put", "-r", dir}
			if form == "files" {
				args = append(append([]string{"put"}, files...), "up/")
			}
			r.partial(1, func() string { return r.listedAs(maxFilesPerCommit) },
				[]string{"1 file was uploaded before this.", "the link was lost"}, args...)
		})
	}
}

func TestPutPartialResultNotPrinted(t *testing.T) {
	for _, form := range []string{"file", "folder"} {
		t.Run(form, func(t *testing.T) {
			r := newRig(t)
			dir, files := partialFiles(t, 1)
			args := []string{"put", files[0], "up/f000"}
			if form == "folder" {
				args = []string{"put", "-r", dir}
			}
			var errOut bytes.Buffer
			env := Env{Stdin: strings.NewReader(""), Stdout: brokenWriter{}, Stderr: &errOut, Getenv: func(string) string { return "" }}
			status := run(t.Context(), env, args)
			if status != 1 || !strings.Contains(errOut.String(), "The upload is done, but the result could not be printed") {
				t.Errorf("status %d, stderr %q", status, errOut.String())
			}
			if got := r.read("up/f000"); got != "." {
				t.Errorf("on the drive: %q", got)
			}
		})
	}
}

func TestPutPartialChangedWhileRead(t *testing.T) {
	r := newRig(t)
	file := filepath.Join(t.TempDir(), "big")
	partialWrite(t, file, strings.Repeat("a", api.MaxInline+1))
	r.drive = onMissing{r.drive, func() { partialWrite(t, file, strings.Repeat("b", api.MaxInline+1)) }}
	r.partial(1, func() string { return "" }, []string{file + ": The file changed while it was being read."}, "put", file, "up/big")
}

func TestPutRefusesAMixOfTwoVersions(t *testing.T) {
	r := newRig(t)
	const size = 40 * api.BlockSize // more than is read before the first question
	r.write("known", strings.Repeat("a", api.BlockSize))
	file := filepath.Join(t.TempDir(), "big")
	partialWrite(t, file, strings.Repeat("a", size))
	r.drive = onMissing{r.drive, func() { partialWrite(t, file, strings.Repeat("b", size)) }}
	r.partial(1, func() string { return "" }, []string{file + ": The file changed while it was being read."}, "put", file, "up/big")
	if status, out, _ := r.cli("", "ls", "up"); status == 0 {
		t.Errorf("saved: %q", out)
	}
}
