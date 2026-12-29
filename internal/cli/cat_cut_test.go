package cli

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

// cutRead answers for one block in place of the drive.
type cutRead struct {
	api.Drive
	hash   string
	answer func(ctx context.Context) (io.ReadCloser, error)
}

func (d cutRead) ReadBlock(ctx context.Context, hash string, offset, length int64) (io.ReadCloser, error) {
	if hash == d.hash {
		return d.answer(ctx)
	}
	return d.Drive.ReadBlock(ctx, hash, offset, length)
}

func TestCatSaysWhichFileWasCutShort(t *testing.T) {
	r := newRig(t)
	r.write("a.txt", "first\n")
	start := strings.Repeat("a", api.BlockSize)
	e := r.write("big.txt", start+"the end")
	m, err := r.seed.Manifest(t.Context(), e.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	text := func(s string) func(context.Context) (io.ReadCloser, error) {
		return func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(s)), nil }
	}
	refuse := func(code api.Code, s string) func(context.Context) (io.ReadCloser, error) {
		return func(context.Context) (io.ReadCloser, error) { return nil, api.Errorf(code, "%s", s) }
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	for _, c := range []struct {
		name   string
		answer func(context.Context) (io.ReadCloser, error)
		status int
		said   string
	}{
		{"unreachable", refuse(api.CodeUnavailable, "Cannot reach the server."), ExitFailed, "Cannot reach the server."},
		{"denied", refuse(api.CodeForbidden, "Not yours."), ExitDenied, "Not yours."},
		{"short", text("the"), ExitFailed, "Part of the file did not arrive. Try again."},
		{"damaged", text("THE END"), ExitFailed, "Part of big.txt came back damaged. Try again."},
		{"stopped", func(ctx context.Context) (io.ReadCloser, error) { stop(); return nil, ctx.Err() }, ExitFailed, "Stopped before the end."},
	} {
		t.Run(c.name, func(t *testing.T) {
			old := r.drive
			defer func() { r.drive = old }()
			r.drive = cutRead{old, m.Blocks[1], c.answer}
			in := t.Context()
			if c.name == "stopped" {
				in = ctx
			}
			var out, errOut bytes.Buffer
			env := Env{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut, Getenv: func(string) string { return "" }}
			status := run(in, env, []string{"cat", "a.txt", "big.txt"})
			if status != c.status || !strings.HasPrefix(out.String(), "first\n"+start) {
				t.Errorf("status %d, %d bytes of output", status, out.Len())
			}
			if want := "bonito cat: big.txt: " + c.said + " The output is incomplete.\n"; errOut.String() != want {
				t.Errorf("said %q, want %q", errOut.String(), want)
			}
		})
	}

	r.drive = cutRead{r.drive, m.Blocks[1], refuse(api.CodeUnavailable, "Cannot reach the server.")}
	if status, out, errOut := r.cli("", "cat", "--json", "big.txt"); status != ExitFailed || out != "" || errOut != "bonito cat: big.txt: Cannot reach the server.\n" {
		t.Errorf("--json: status %d, stdout %q, stderr %q", status, out, errOut)
	}
}

type fullOutput struct{}

func (fullOutput) Write([]byte) (int, error) { return 0, io.ErrShortWrite }

func TestCatDoesNotBlameTheFileForItsOutput(t *testing.T) {
	r := newRig(t)
	r.write("a.txt", "first\n")
	var errOut bytes.Buffer
	env := Env{Stdin: strings.NewReader(""), Stdout: fullOutput{}, Stderr: &errOut, Getenv: func(string) string { return "" }}
	if status := run(t.Context(), env, []string{"cat", "a.txt"}); status != ExitFailed || errOut.String() != "bonito cat: short write\n" {
		t.Errorf("status %d, %q", status, errOut.String())
	}
}

func TestCatOfLinesThatDidArriveSucceeds(t *testing.T) {
	r := newRig(t)
	e := r.write("a.txt", "one\ntwo\n")
	m, err := r.seed.Manifest(t.Context(), e.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	r.drive = cutRead{r.drive, m.Blocks[0], func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("one\nt")), nil
	}}
	r.expect(0, "one\n", "", "cat", "--lines", "1:1", "a.txt")
	r.expect(ExitFailed, "one\nt", "a.txt: Part of the file did not arrive.", "cat", "--lines", "1:2", "a.txt")
}
